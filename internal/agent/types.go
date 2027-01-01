// Package agent defines the panel/agent wire format and the Linux collector.
package agent

// Version may be supplied by the release build via -ldflags -X.
var Version = "dev"

// PublicKey is the base64-encoded Ed25519 public key embedded at release time.
var PublicKey string

const (
	EnrollPath = "/api/agent/enroll"
	ReportPath = "/api/agent/report"
	PollPath   = "/api/agent/poll"
)

type PollRequest struct {
	ID     string `json:"id"`
	BootID string `json:"bootId"`
}

type EnrollRequest struct {
	Code        string `json:"code"`
	Hostname    string `json:"hostname"`
	BootID      string `json:"bootId"`
	Arch        string `json:"arch"`
	Version     string `json:"version"`
	AllowReboot bool   `json:"allowReboot"`
}

type EnrollResponse struct {
	ID       string `json:"id"`
	Token    string `json:"token"`
	Interval int    `json:"interval"`
}

type Control struct {
	ID, Boot, Target, Op string
	Expires              int64
}
type Report struct {
	Control     bool      `json:"control,omitempty"`
	ControlID   string    `json:"controlId,omitempty"`
	ControlOK   bool      `json:"controlOK,omitempty"`
	ID          string    `json:"id"`
	BootID      string    `json:"bootId"`
	Hostname    string    `json:"hostname"`
	Version     string    `json:"version"`
	Arch        string    `json:"arch"`
	AllowReboot bool      `json:"allowReboot"`
	CPU         float64   `json:"cpu"`
	Load1       float64   `json:"load1"`
	Load5       float64   `json:"load5"`
	Load15      float64   `json:"load15"`
	Uptime      uint64    `json:"uptime"`
	MemTotal    uint64    `json:"memTotal"`
	MemAvail    uint64    `json:"memAvail"`
	SwapTotal   uint64    `json:"swapTotal"`
	SwapFree    uint64    `json:"swapFree"`
	RX          uint64    `json:"rx"`
	TX          uint64    `json:"tx"`
	RXRate      float64   `json:"rxRate"`
	TXRate      float64   `json:"txRate"`
	Connections int       `json:"connections"`
	LatencyMS   *float64  `json:"latencyMs"`
	LossPct     *float64  `json:"lossPct"`
	Disks       []Disk    `json:"disks"`
	Services    []Service `json:"services"`
	JobID       string    `json:"jobId,omitempty"`
	JobResult   string    `json:"jobResult,omitempty"`
	CanUpdate   bool      `json:"canUpdate"`
	UpdateID    string    `json:"updateId,omitempty"`
	UpdateError string    `json:"updateError,omitempty"`
}

type Disk struct {
	Mount      string  `json:"mount"`
	Total      uint64  `json:"total"`
	Free       uint64  `json:"free"`
	Inodes     uint64  `json:"inodes"`
	InodesFree uint64  `json:"inodesFree"`
	Busy       float64 `json:"busy"`
}

type Service struct {
	Name   string  `json:"name"`
	Kind   string  `json:"kind"`  // systemd or docker
	State  string  `json:"state"` // running, stopped or unknown
	CPU    float64 `json:"cpu"`   // -1 when no measurement
	Memory uint64  `json:"memory"`
}

type Directive struct {
	Control    *Control `json:"control,omitempty"`
	Interval   int      `json:"interval"`
	Units      []string `json:"units"`
	Containers []string `json:"containers"`
	Reboot     *Reboot  `json:"reboot,omitempty"`
	Update     *Update  `json:"update,omitempty"`
}

// Update is signed for exactly one architecture, version and binary SHA-256.
type Update struct {
	ID        string `json:"id"`
	Version   string `json:"version"`
	Signature string `json:"signature"`
	Expires   int64  `json:"expires"`
}

// Expires is a UTC Unix timestamp in seconds.
type Reboot struct {
	ID      string `json:"id"`
	BootID  string `json:"bootId"`
	Expires int64  `json:"expires"`
}
