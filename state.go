package main

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

type PendingInfo struct {
	LastTs int64  `json:"last_ts"`
	Runs   int    `json:"runs"`
	Why    string `json:"why,omitempty"`
}

type State struct {
	mu             sync.Mutex
	path           string
	Synced         map[string]int64          `json:"synced"`          // dest path -> size
	CheckedDone    map[string]map[string]any `json:"checked_done"`    // key -> info (win_notfound skip etc.)
	PendingRecheck map[string]*PendingInfo   `json:"pending_recheck"` // infohash -> info
	LastRecheckTs  map[string]int64          `json:"last_recheck_ts"`
	DeadList       map[string]map[string]any `json:"dead_list"` // patrol-kicked hashes
}

func loadState(path string) *State {
	s := &State{path: path, Synced: map[string]int64{}, CheckedDone: map[string]map[string]any{},
		PendingRecheck: map[string]*PendingInfo{}, LastRecheckTs: map[string]int64{}, DeadList: map[string]map[string]any{}}
	data, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(data, s)
	}
	if s.Synced == nil {
		s.Synced = map[string]int64{}
	}
	if s.CheckedDone == nil {
		s.CheckedDone = map[string]map[string]any{}
	}
	if s.PendingRecheck == nil {
		s.PendingRecheck = map[string]*PendingInfo{}
	}
	if s.LastRecheckTs == nil {
		s.LastRecheckTs = map[string]int64{}
	}
	if s.DeadList == nil {
		s.DeadList = map[string]map[string]any{}
	}
	return s
}

func (s *State) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *State) TouchPending(hash string) {
	if p, ok := s.PendingRecheck[hash]; ok {
		p.Runs++
		p.LastTs = time.Now().Unix()
	} else {
		s.PendingRecheck[hash] = &PendingInfo{LastTs: time.Now().Unix(), Runs: 1}
	}
}
