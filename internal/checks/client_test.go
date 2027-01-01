package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func decodeMeasurement(t *testing.T, raw string) measurement {
	t.Helper()
	var m measurement
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestProbeOutcomes(t *testing.T) {
	ok := `{"result":{"status":"finished","stats":{"rcv":3,"total":3,"avg":21.4},"timings":[{"rtt":22.0}]}}`
	lost := `{"result":{"status":"finished","stats":{"rcv":0,"total":3,"avg":null}}}`
	bad := `{"result":{"status":"failed","failureSource":"target"}}`
	offline := `{"result":{"status":"offline"}}`
	internal := `{"result":{"status":"failed","failureSource":"internal"}}`
	resolver := `{"result":{"status":"failed","failureSource":"resolver"}}`
	for _, tc := range []struct {
		body           string
		total, ok, bad int
		state          string
	}{
		{ok, 1, 1, 0, "up"},
		{ok, 3, 1, 0, "unknown"},
		{lost + "," + ok, 2, 1, 1, "partial"},
		{lost + "," + ok + "," + bad, 3, 1, 2, "down"},
		{ok + "," + ok + "," + lost, 3, 2, 1, "partial"},
		{offline + "," + internal + "," + resolver, 3, 0, 0, "unknown"},
		{bad + "," + offline + "," + resolver, 3, 0, 1, "unknown"},
		{"", 3, 0, 0, "unknown"},
	} {
		r := assess(decodeMeasurement(t, `{"status":"finished","results":[`+tc.body+`]}`), "RU", "tcp", tc.total)
		if r.State != tc.state || r.OK != tc.ok || r.Failed != tc.bad || tc.ok > 0 && r.Ms != 21.4 {
			t.Fatalf("bad outcome %+v %+v", tc, r)
		}
	}
	m := decodeMeasurement(t, `{"status":"finished","results":[
  {"result":{"status":"finished","statusCode":404,"tls":{"authorized":true,"protocol":"TLSv1.3","expiresAt":"2028-07-14T08:20:12.000Z"},"timings":{"total":33}}},
  {"result":{"status":"finished","statusCode":500,"tls":{"authorized":false,"protocol":"TLSv1.3","expiresAt":"2027-01-03T08:00:00Z"},"timings":{"total":77}}}
 ]}`)
	r := assess(m, "DE", "https", 2)
	if r.OK != 2 || r.Ms != 55 || r.Trusted != 1 || r.Expires != "2027-01-03" || r.Note == "" {
		t.Fatal(r)
	}
}

func TestRequestIncludesOnlyPublicFields(t *testing.T) {
	c := Config{Name: "secret-name", Host: "foo.example.org", Port: 8443, Kind: "xhttp", Method: "https", SNI: "front.example.org"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"tcp", "https"} {
		c.Method = method
		raw, err := buildRequest(c, "RU+AS77+MOSCOW")
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Type               string
			Target             string
			Locations          []location
			MeasurementOptions struct {
				Port     int
				Protocol string
				Request  map[string]string
			}
		}
		if err = json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "xhttp") || len(body.Locations) != 1 || body.Locations[0].Limit != 3 || body.Locations[0].ASN != 77 || body.Locations[0].City != "MOSCOW" || body.Locations[0].Tags[0] != "eyeball-network" {
			t.Fatal(string(raw))
		}
		o := body.MeasurementOptions
		if o.Port != 8443 || body.Target != c.Host {
			t.Fatal(string(raw))
		}
		if method == "tcp" && (body.Type != "ping" || o.Protocol != "TCP" || o.Request != nil || strings.Contains(string(raw), c.SNI)) {
			t.Fatal(string(raw))
		}
		if method == "https" && (body.Type != "http" || o.Protocol != "HTTPS" || o.Request["host"] != c.SNI || o.Request["method"] != "HEAD" || len(o.Request) != 2) {
			t.Fatal(string(raw))
		}
	}
}

func limitData(remaining int) string {
	return fmt.Sprintf(`{"rateLimit":{"measurements":{"create":{"type":"user","limit":500,"remaining":%d,"reset":1200}}},"credits":{"remaining":50}}`, remaining)
}

const successful = `{"status":"finished","results":[{"result":{"status":"finished","stats":{"total":3,"rcv":3,"avg":32.5}}}]}`

func localClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	api := httptest.NewServer(h)
	t.Cleanup(api.Close)
	cl := NewClient("test-token")
	cl.api = api.URL + "/v1"
	return cl
}

func TestPollingAndCredits(t *testing.T) {
	var creates, polls atomic.Int32
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.URL.Path != "/v1/measurements/a3" && auth != "Bearer test-token" {
			t.Error("wrong credential handling")
		}
		switch r.URL.Path {
		case "/v1/limits":
			io.WriteString(w, limitData(0))
		case "/v1/measurements":
			creates.Add(1)
			w.WriteHeader(202)
			io.WriteString(w, `{"id":"a3"}`)
		case "/v1/measurements/a3":
			if auth != "" {
				t.Error("credential on public result")
			}
			if polls.Add(1) == 1 {
				w.Header().Set("ETag", `"v1"`)
				io.WriteString(w, `{"status":"in-progress"}`)
				return
			}
			if r.Header.Get("If-None-Match") != `"v1"` {
				t.Error("no ETag sent")
			}
			io.WriteString(w, successful)
		default:
			t.Error("unexpected request")
		}
	})
	c := baseConfig()
	c.Probes = 1
	ctx := context.Background()
	if r := client.Check(ctx, c, 2, false); r[0].State != "unknown" || creates.Load() != 0 || client.Quota().Used != 0 {
		t.Fatal(r)
	}
	if r := client.Check(ctx, c, 2, true); r[0].State != "up" || creates.Load() != 1 || polls.Load() != 2 {
		t.Fatal(r)
	}
	q := client.Quota()
	if q.Used != 1 || q.Remaining != 0 || q.Credits != 49 || q.Reset < time.Now().Unix() {
		t.Fatal(q)
	}
}

func TestSharedBudgetAcrossConcurrentRunsAndRestart(t *testing.T) {
	var creates atomic.Int32
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/limits":
			io.WriteString(w, limitData(499))
		case "/v1/measurements":
			creates.Add(1)
			w.WriteHeader(202)
			io.WriteString(w, `{"id":"test"}`)
		default:
			io.WriteString(w, successful)
		}
	})
	c := baseConfig()
	c.Probes = 1
	now := time.Now().Unix()
	client.RestoreUsage([]int64{now - 3700, now - 200})
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); client.Check(context.Background(), c, 4, false) }()
	}
	wg.Wait()
	if creates.Load() != 3 || len(client.Usage()) != 4 {
		t.Fatal(creates.Load(), client.Usage())
	}
	again := NewClient("")
	again.api = client.api
	again.RestoreUsage(client.Usage())
	if r := again.Check(context.Background(), c, 4, false); r[0].Note != errLocal.Error() || creates.Load() != 3 {
		t.Fatal(r)
	}
}

func TestUnknownOnAPIFailures(t *testing.T) {
	for _, status := range []int{401, 422, 429, 502} {
		client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/limits" {
				io.WriteString(w, limitData(499))
				return
			}
			w.WriteHeader(status)
			io.WriteString(w, "private details")
		})
		c := baseConfig()
		r := client.Check(context.Background(), c, 9, false)[0]
		if r.State != "unknown" || r.Failed != 0 || strings.Contains(r.Note, "private") || r.Note == "" {
			t.Fatal(r)
		}
	}
}
