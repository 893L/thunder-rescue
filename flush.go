package main

import (
	"fmt"
	"sort"
	"time"
)

var checkingStates = map[string]bool{
	"checkingDL": true, "checkingUP": true, "queuedCheckingDL": true, "queuedCheckingUP": true,
	"checkingResumeData": true,
}

type flushResult struct {
	PendingBefore int
	Dropped       int
	SkippedDead   int
	Eligible      int
	Rechecked     []string
}

// FlushPendingRechecks mirrors the Python broadcast flush: drop completed,
// skip dead-file anomalies, respect quiet/gap/checking/speed gates.
func FlushPendingRechecks(cfg *Config, qb QBitClient, st *State, apply bool) (*flushResult, error) {
	res := &flushResult{PendingBefore: len(st.PendingRecheck)}
	torrents, err := qb.Torrents()
	if err != nil {
		return res, err
	}
	byHash := map[string]QBitTorrent{}
	checking := 0
	for _, t := range torrents {
		byHash[lowerHash(t.Hash)] = t
		if checkingStates[t.State] {
			checking++
		}
	}
	now := time.Now().Unix()
	type elig struct {
		hash string
		left int64
		runs int
		prog float64
	}
	var cands []elig
	for h, info := range st.PendingRecheck {
		hl := lowerHash(h)
		qt, ok := byHash[hl]
		if !ok || qt.Progress >= 1.0 {
			res.Dropped++
			if apply {
				delete(st.PendingRecheck, hl)
			}
			continue
		}
		if checkingStates[qt.State] {
			continue
		}
		if float64(qt.Dlspeed) > cfg.MaxDownloadSpeedMiB*1048576 {
			continue
		}
		if now-info.LastTs < int64(cfg.RecheckQuietSec) {
			continue
		}
		if now-st.LastRecheckTs[hl] < int64(cfg.RecheckGapSec) {
			continue
		}
		if info.Runs >= 4 && qt.Progress < 0.005 {
			res.SkippedDead++
			continue
		}
		cands = append(cands, elig{hash: hl, left: qt.AmountLeft, runs: info.Runs, prog: qt.Progress})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].left != cands[j].left {
			return cands[i].left < cands[j].left
		}
		if cands[i].runs != cands[j].runs {
			return cands[i].runs < cands[j].runs
		}
		return cands[i].prog > cands[j].prog
	})
	res.Eligible = len(cands)
	slots := cfg.RecheckMaxPerRun - checking
	if slots < 0 {
		slots = 0
	}
	if len(cands) > slots {
		cands = cands[:slots]
	}
	for _, c := range cands {
		if apply {
			if err := qb.Recheck(c.hash); err != nil {
				return res, fmt.Errorf("recheck %s: %w", c.hash[:10], err)
			}
			delete(st.PendingRecheck, c.hash)
			st.LastRecheckTs[c.hash] = now
		}
		res.Rechecked = append(res.Rechecked, c.hash)
	}
	return res, nil
}
