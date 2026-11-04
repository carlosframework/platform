package replicas

import "time"

// Copy is platform launch evidence plus the latest private health observation.
// Socket is local-only; the hub must never choose a dial path from JSON.
type Copy struct {
	Host               string    `json:"host"`
	Account            string    `json:"account"`
	App                string    `json:"app"`
	Fleet              string    `json:"fleet"`
	Box                string    `json:"box"`
	BootID             string    `json:"boot_id"`
	Incarnation        string    `json:"incarnation"`
	AssignmentRevision uint64    `json:"assignment_revision"`
	Generation         uint64    `json:"generation"`
	Version            string    `json:"version"`
	Digest             string    `json:"digest"`
	State              string    `json:"state"`
	Reason             string    `json:"reason,omitempty"`
	Healthy            bool      `json:"healthy"`
	ObservedAt         time.Time `json:"observed_at"`
	WorkersRunning     int       `json:"workers_running"`
	WorkersDeclared    int       `json:"workers_declared"`
	Socket             string    `json:"-"`
}

type Snapshot struct {
	Host        string `json:"host"`
	Account     string `json:"account"`
	App         string `json:"app"`
	Incarnation string `json:"incarnation"`
	Revision    uint64 `json:"revision"`
	Desired     int    `json:"desired"`
	Copies      []Copy `json:"copies"`
}

// HealthyStatus accepts final HTTP responses below 500, including redirects.
func HealthyStatus(code int) bool { return code >= 200 && code < 500 }
