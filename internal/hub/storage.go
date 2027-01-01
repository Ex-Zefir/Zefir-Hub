package hub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"zefir/internal/agent"
	"zefir/internal/bot"
	"zefir/internal/checks"
)

type M = map[string]any

const (
	serviceHistory = "serviceHistory"
	hotSamples     = 120
	chartSamples   = 500
)

type Config struct {
	URL, Listen, Data, Telegram, Globalping, Repo, PublicKey, Assets, Version, BotName string
	Owner                                                                              int64
	Demo                                                                               bool
}
type Settings struct {
	XrayParallel int   `json:"xrayParallel"`
	Interval     int   `json:"interval"`
	Days         int   `json:"days"`
	Detail       int   `json:"detail"`
	Budget       int   `json:"budget"`
	AllowPaid    bool  `json:"allowPaid"`
	Group        int64 `json:"group"`
}
type Point struct {
	At  int64   `json:"at"`
	CPU float64 `json:"cpu"`
	RAM float64 `json:"ram"`
	RX  float64 `json:"rx"`
	TX  float64 `json:"tx"`
}
type Node struct {
	Agent      agentView    `json:"agent"`
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	Units      []string     `json:"units"`
	Containers []string     `json:"containers"`
	LimitGB    float64      `json:"limitGB"`
	Day        int          `json:"day"`
	Used       uint64       `json:"used"`
	Last       int64        `json:"last"`
	Report     agent.Report `json:"report"`
	History    []Point      `json:"history"`
	Created    int64        `json:"created"`
	Cool       int64        `json:"cool"`
}
type machine struct {
	Node
	Upgrade                     *upgradeJob
	Code, Token, Month          string
	Expires, CPUStart, RAMStart int64
	Job                         *job
}
type job struct {
	Plan                                           *batch
	ID, NodeID, Boot, Phase                        string
	User, Chat, Message, Requested, Accepted, Sent int64
}
type event struct {
	ID   string `json:"id"`
	At   int64  `json:"at"`
	Text string `json:"text"`
}
type database struct {
	Groups   []collection
	Orders   map[string][]string
	Bindings map[string]binding
	Batch    *batch
	Schema   int
	Admins   []int64
	Settings Settings
	Machines map[string]*machine
	Alerts   map[string]event
	Audit    []event
	Usage    []int64
	Contacts map[int64]string
	Release  release
}
type session struct {
	User, Expires int64
	Mini          bool
}
type Hub struct {
	xui         xuiSettings
	xuiRevision uint64
	xuiSaved    bool
	hostBoot    string
	Config
	mu              sync.Mutex
	db              *bolt.DB
	d               database
	services        map[string]*checks.Service
	running         map[string]bool
	sessions, links map[string]session
	tickets         map[string]job
	gp              *checks.Client
	xray            *checks.XrayPool
	tg              *bot.Bot
	ctx             context.Context
	updating        bool
	exit            chan struct{}
	sshLimit        chan struct{}
	edits           chan updateMsg
	lastCleanup     int64
	artifacts       sync.Mutex
	agentPaths      sync.Map
	switching       bool
}

func token() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func hash(v string) string { x := sha256.Sum256([]byte(v)); return hex.EncodeToString(x[:]) }
func now() int64           { return time.Now().Unix() }
func bytesOf(a any) json.RawMessage {
	b, e := json.Marshal(a)
	if e != nil {
		panic(e)
	}
	return b
}
func open(ctx context.Context, c Config) (*Hub, error) {
	rebootPhoto, err := files.ReadFile("web/tg-reboot.jpg")
	if err != nil {
		return nil, err
	}
	if e := os.MkdirAll(c.Data, 0700); e != nil {
		return nil, e
	}
	db, e := bolt.Open(filepath.Join(c.Data, "hub.db"), 0600, &bolt.Options{Timeout: time.Second})
	if e != nil {
		return nil, e
	}
	h := &Hub{hostBoot: localBoot(), Config: c, db: db, ctx: ctx, services: map[string]*checks.Service{}, running: map[string]bool{}, sessions: map[string]session{}, links: map[string]session{}, tickets: map[string]job{}, gp: checks.NewClient(c.Globalping), exit: make(chan struct{}), sshLimit: make(chan struct{}, 2)}
	if err := h.loadXUI(); err != nil {
		db.Close()
		return nil, err
	}
	h.edits = make(chan updateMsg, 128)
	h.tg = bot.New(c.Telegram, c.URL, rebootPhoto, h.dispatch)
	if err := h.tg.RestoreCleanup(db); err != nil {
		db.Close()
		return nil, err
	}
	budget := 240
	if c.Globalping != "" {
		budget = 480
	}
	h.d = database{Schema: 1, Settings: Settings{XrayParallel: 1, Interval: 30, Days: 30, Detail: 60, Budget: budget}, Machines: map[string]*machine{}, Alerts: map[string]event{}, Admins: []int64{}, Contacts: map[int64]string{}}
	e = db.Update(func(tx *bolt.Tx) error {
		for _, k := range []string{"state", "services", "history", serviceHistory} {
			if _, e := tx.CreateBucketIfNotExists([]byte(k)); e != nil {
				return e
			}
		}
		if b := tx.Bucket([]byte("state")).Get([]byte("data")); b != nil {
			if err := json.Unmarshal(b, &h.d); err != nil {
				return err
			}
			if h.d.Schema != 1 {
				return errors.New("несовместимая версия БД")
			}
		}
		return tx.Bucket([]byte("services")).ForEach(func(_, v []byte) error {
			var s checks.Service
			if e := json.Unmarshal(v, &s); e != nil {
				return e
			}
			if b := tx.Bucket([]byte(serviceHistory)).Bucket([]byte(s.ID)); b != nil {
				c := b.Cursor()
				cut := now() - int64(h.d.Settings.Days)*86400
				for k, data := c.Last(); k != nil && len(s.History) < hotSamples && sampleTime(k) >= cut; k, data = c.Prev() {
					var p checks.Sample
					if err := json.Unmarshal(data, &p); err != nil {
						return err
					}
					s.History = append(s.History, p)
				}
				slices.Reverse(s.History)
			}
			h.services[s.ID] = &s
			return nil
		})
	})
	if e != nil {
		db.Close()
		return nil, e
	}
	h.gp.RestoreUsage(h.d.Usage)
	h.d.Release.Previous = h.previous()
	h.d.Release.Available = newer(h.d.Release.Latest, h.Version)
	for _, n := range h.d.Machines {
		if j := n.Upgrade; j != nil && (j.Phase == "preparing" || j.Phase == "ssh") {
			h.upgradeStatus(n, "failed", "Панель перезапустилась. Проверьте версию агента перед повтором.")
		}
	}
	return h, nil
}

// Commits are synchronous. Nothing (including a reboot directive) may be returned before the journal is durable.
func (h *Hub) persist(changes ...string) {
	h.d.Usage = h.gp.Usage()
	e := h.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket([]byte("state")).Put([]byte("data"), bytesOf(h.d)); err != nil {
			return err
		}
		for _, id := range changes {
			b := tx.Bucket([]byte("services"))
			if s := h.services[id]; s != nil {
				if err := storeSamples(tx, s); err != nil {
					return err
				}
				meta := *s
				meta.History = nil
				if err := b.Put([]byte(id), bytesOf(meta)); err != nil {
					return err
				}
			} else if m := h.d.Machines[id]; m != nil {
				if len(m.History) > 0 {
					p := m.History[len(m.History)-1]
					if err := tx.Bucket([]byte("history")).Put([]byte(fmt.Sprintf("%s:%012d", id, p.At)), bytesOf(p)); err != nil {
						return err
					}
				}
			} else {
				if err := b.Delete([]byte(id)); err != nil {
					return err
				}
				if err := dropSamples(tx, id); err != nil {
					return err
				}
				if err := prune(tx, id, 1<<60); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if e != nil {
		log.Fatal("ошибка записи в БД: ", e)
	}
}
func sampleKey(at int64) []byte {
	return binary.BigEndian.AppendUint64(nil, uint64(at))
}
func sampleTime(k []byte) int64 {
	return int64(binary.BigEndian.Uint64(k))
}
func dropSamples(tx *bolt.Tx, id string) error {
	b := tx.Bucket([]byte(serviceHistory))
	if b.Bucket([]byte(id)) == nil {
		return nil
	}
	return b.DeleteBucket([]byte(id))
}

// Each check adds one row to its service's ordered time series. Only the
// recent tail stays in memory. A changed endpoint resets Last and its series.
func storeSamples(tx *bolt.Tx, s *checks.Service) error {
	if s.Last == 0 {
		return dropSamples(tx, s.ID)
	}
	if len(s.History) == 0 {
		return nil
	}
	b, err := tx.Bucket([]byte(serviceHistory)).CreateBucketIfNotExists([]byte(s.ID))
	if err != nil {
		return err
	}
	var last int64
	if k, _ := b.Cursor().Last(); k != nil {
		last = sampleTime(k)
	}
	i := len(s.History)
	for i > 0 && s.History[i-1].At > last {
		i--
	}
	if i == len(s.History) {
		i--
	}
	for _, p := range s.History[i:] {
		if err := b.Put(sampleKey(p.At), bytesOf(p)); err != nil {
			return err
		}
	}
	// Multiple manual checks can finish in the same second. Keep the final
	// value just as the timestamp-keyed store does.
	n := 0
	for _, p := range s.History {
		if n > 0 && s.History[n-1].At == p.At {
			n--
		}
		s.History[n] = p
		n++
	}
	s.History = s.History[max(0, n-hotSamples):n]
	return nil
}

// Return every point for short series. For a long period seek directly to
// evenly spaced timestamps, always including both endpoints of the series.
func (h *Hub) servicePoints(s *checks.Service, from int64) ([]checks.Sample, error) {
	out := make([]checks.Sample, 0)
	err := h.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(serviceHistory)).Bucket([]byte(s.ID))
		if b == nil {
			// Demo services are seeded in memory.
			for _, p := range s.History {
				if p.At >= from {
					out = append(out, p)
				}
			}
			return nil
		}
		c := b.Cursor()
		k, _ := c.Seek(sampleKey(max(0, from)))
		if k == nil {
			return nil
		}
		first := sampleTime(k)
		keys := make([]int64, 0, chartSamples)
		for ; k != nil && len(keys) < chartSamples; k, _ = c.Next() {
			keys = append(keys, sampleTime(k))
		}
		if k != nil {
			k, _ = c.Last()
			last := sampleTime(k)
			keys = keys[:1]
			for i := int64(1); i < chartSamples-1; i++ {
				at := first + (last-first)*i/(chartSamples-1)
				if at <= keys[len(keys)-1] {
					continue
				}
				k, _ := c.Seek(sampleKey(at))
				if t := sampleTime(k); t < last {
					keys = append(keys, t)
				}
			}
			keys = append(keys, last)
		}
		for _, t := range keys {
			var p checks.Sample
			if err := json.Unmarshal(b.Get(sampleKey(t)), &p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

func prune(tx *bolt.Tx, id string, cut int64) error {
	c := tx.Bucket([]byte("history")).Cursor()
	prefix := id + ":"
	end := fmt.Sprintf("%s%012d", prefix, cut)
	if cut > 999999999999 {
		end = prefix + "~"
	}
	// Delete can shift a materialized leaf under the cursor. Seek the
	// removed key again to visit its successor without skipping a row.
	resume := []byte(prefix)
	for {
		k, _ := c.Seek(resume)
		if k == nil || !strings.HasPrefix(string(k), prefix) || string(k) >= end {
			break
		}
		resume = append(resume[:0], k...)
		if e := c.Delete(); e != nil {
			return e
		}
	}
	return nil
}
func (h *Hub) points(id string, from int64) []Point {
	var out []Point
	step := max(int64(0), (now()-from)/500)
	_ = h.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte("history")).Cursor()
		prefix := id + ":"
		for k, v := c.Seek([]byte(fmt.Sprintf("%s%012d", prefix, from))); k != nil && strings.HasPrefix(string(k), prefix); {
			var p Point
			if json.Unmarshal(v, &p) == nil {
				out = append(out, p)
				if step > 1 {
					k, v = c.Seek([]byte(fmt.Sprintf("%s%012d", prefix, p.At+step)))
					continue
				}
			}
			k, v = c.Next()
		}
		return nil
	})
	return out
}
func (h *Hub) cleanup(t int64) {
	cut := t - int64(h.d.Settings.Days)*86400
	for _, s := range h.services {
		i := 0
		for i < len(s.History) && s.History[i].At < cut {
			i++
		}
		if i > 0 {
			s.History = s.History[i:]
		}
	}
	if err := h.db.Update(func(tx *bolt.Tx) error {
		for id := range h.services {
			b := tx.Bucket([]byte(serviceHistory)).Bucket([]byte(id))
			if b == nil {
				continue
			}
			c := b.Cursor()
			for k, _ := c.First(); k != nil && sampleTime(k) < cut; k, _ = c.First() {
				if err := c.Delete(); err != nil {
					return err
				}
			}
		}
		for id, m := range h.d.Machines {
			m.History = slices.DeleteFunc(m.History, func(p Point) bool { return p.At < cut })
			if err := prune(tx, id, cut); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		log.Print("история: ", err)
	}
	h.persist()
}
func (h *Hub) role(u int64) bool { return u > 0 && (u == h.Owner || slices.Contains(h.d.Admins, u)) }
func (h *Hub) audit(text string) {
	h.d.Audit = append([]event{{token()[:12], now(), text}}, h.d.Audit...)
	h.d.Audit = h.d.Audit[:min(250, len(h.d.Audit))]
}
func (h *Hub) list() []checks.Service {
	a := make([]checks.Service, 0, len(h.services))
	for _, s := range h.services {
		a = append(a, *s)
	}
	sort.Slice(a, func(i, j int) bool { return earlier(h.d.Orders["services"], a[i].ID, a[j].ID, a[i].Name, a[j].Name) })
	return a
}
func (h *Hub) snapshot(u int64) json.RawMessage {
	nodes := []Node{}
	for _, n := range h.d.Machines {
		view := n.Node
		view.Agent = h.agentView(n)
		nodes = append(nodes, view)
	}
	sort.Slice(nodes, func(i, j int) bool {
		return earlier(h.d.Orders["nodes"], nodes[i].ID, nodes[j].ID, nodes[i].Name, nodes[j].Name)
	})
	alerts := []event{}
	for _, a := range h.d.Alerts {
		alerts = append(alerts, a)
	}
	sort.Slice(alerts, func(i, j int) bool { return alerts[i].At > alerts[j].At })
	services := h.list()
	for i, s := range services {
		if u != h.Owner {
			services[i].Outbound = ""
		}
		services[i].History = s.History[max(0, len(s.History)-hotSamples):]
	}
	quota := h.gp.Quota()
	quota.Budget = h.d.Settings.Budget
	return bytesOf(M{"groups": h.d.Groups, "bindings": h.d.Bindings, "batch": h.d.Batch, "panelNode": h.panelNode(), "version": h.Version, "user": u, "owner": h.Owner, "admins": h.d.Admins, "settings": h.d.Settings, "xuiConfigured": u == h.Owner && h.xui.URL != "" && h.xui.Token != "", "nodes": nodes, "alerts": alerts, "audit": h.d.Audit, "quota": quota, "services": services, "release": h.d.Release, "url": h.URL, "contacts": h.d.Contacts, "demo": h.Demo, "running": h.running, "repo": h.Repo})
}
func (h *Hub) public() json.RawMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []M{}
	for _, s := range h.list() {
		if !s.Public || s.Paused {
			continue
		}
		results := []M{}
		for _, r := range s.Results {
			results = append(results, M{"region": r.Region, "state": r.State, "total": r.Total, "ok": r.OK, "ms": r.Ms})
		}
		out = append(out, M{"name": s.Name, "method": s.Method, "last": s.Last, "state": s.State(), "ms": s.Mean(), "results": results, "history": s.History[max(0, len(s.History)-90):]})
	}
	return bytesOf(M{"services": out, "bot": h.BotName, "demo": h.Demo})
}
