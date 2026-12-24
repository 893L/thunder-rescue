package main

import (
	"fmt"
	"os"
	"time"
)

type kickCandidate struct {
	Task   ThunderTask
	AgeMin float64
}

func analyzeKick(tasks []ThunderTask, cfg *Config, now time.Time) (kick []kickCandidate, activeDL int, cat3ZeroIDs []int64) {
	grace := time.Duration(cfg.PatrolGraceMin) * time.Minute
	for _, t := range tasks {
		isZero := t.TotalReceive == 0 && t.BtRecvSum == 0
		if t.CategoryID == -1 && t.Status == 5 {
			activeDL++
		}
		if t.CategoryID == 3 && isZero {
			cat3ZeroIDs = append(cat3ZeroIDs, t.TaskID)
		}
		if t.CategoryID != -1 || t.Status == 8 || !isZero {
			continue
		}
		age := now.Sub(t.CreationTime())
		if age < grace {
			continue
		}
		kick = append(kick, kickCandidate{Task: t, AgeMin: age.Minutes()})
	}
	// oldest first
	for i := 1; i < len(kick); i++ {
		for j := i; j > 0 && kick[j].AgeMin > kick[j-1].AgeMin; j-- {
			kick[j], kick[j-1] = kick[j-1], kick[j]
		}
	}
	if len(kick) > cfg.PatrolMaxKick {
		kick = kick[:cfg.PatrolMaxKick]
	}
	return kick, activeDL, cat3ZeroIDs
}

type replacement struct {
	Hash    string
	Prog    float64
	SizeGiB float64
	Tier    int
	Torrent QBitTorrent
}

func selectReplacements(torrents []QBitTorrent, inThunder map[string]bool, dead map[string]bool, cfg *Config) ([]replacement, int) {
	type cand struct {
		r  replacement
		nc int
		av float64
	}
	var cands []cand
	for _, t := range torrents {
		h := lowerHash(t.Hash)
		if h == "" || inThunder[h] || dead[h] {
			continue
		}
		if t.Progress >= 1.0 {
			continue
		}
		switch t.State {
		case "queuedDL", "stalledDL", "forcedDL", "pausedDL", "stoppedDL":
		default:
			continue
		}
		if t.Dlspeed > 10240 {
			continue
		}
		szGiB := float64(t.Size) / 1073741824
		if szGiB <= 0 || szGiB > cfg.MaxTorrentGiB {
			continue
		}
		tier := 3
		switch {
		case t.NumComplete > 0 || t.Availability >= 1.0:
			tier = 0
		case t.Progress > 0 && t.Availability > 0:
			tier = 1
		case t.Progress > 0:
			tier = 2
		case szGiB <= 2:
			tier = 3
		default:
			continue
		}
		cands = append(cands, cand{r: replacement{Hash: h, Prog: t.Progress, SizeGiB: szGiB, Tier: tier, Torrent: t}, nc: t.NumComplete, av: t.Availability})
	}
	// sort: tier asc, progress desc, size asc
	for i := 1; i < len(cands); i++ {
		for j := i; j > 0 && candLess(cands[j], cands[j-1]); j-- {
			cands[j], cands[j-1] = cands[j-1], cands[j]
		}
	}
	var picked []replacement
	tot := 0.0
	for _, c := range cands {
		if len(picked) >= cfg.PatrolMaxReplace || tot+c.r.SizeGiB > cfg.PatrolMaxReplaceGiB {
			break
		}
		picked = append(picked, c.r)
		tot += c.r.SizeGiB
	}
	return picked, len(cands)
}

func candLess(a, b struct {
	r  replacement
	nc int
	av float64
}) bool {
	if a.r.Tier != b.r.Tier {
		return a.r.Tier < b.r.Tier
	}
	if a.r.Prog != b.r.Prog {
		return a.r.Prog > b.r.Prog
	}
	return a.r.SizeGiB < b.r.SizeGiB
}

func lowerHash(h string) string {
	b := []byte(h)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// freeZeroAllocs deletes .bt.xltd/.xltd files for BtFile rows with ReceivedSize==0
// belonging to the given task IDs. Returns freed bytes/count. Caller stops Thunder first.
func freeZeroAllocs(cfg *Config, taskIDs []int64) (int64, int, error) {
	if len(taskIDs) == 0 {
		return 0, 0, nil
	}
	tasks, err := Snapshot(cfg.ThunderDBPath)
	if err != nil {
		return 0, 0, err
	}
	byID := map[int64]ThunderTask{}
	for _, t := range tasks {
		byID[t.TaskID] = t
	}
	var freedBytes int64
	freed := 0
	seen := map[string]bool{}
	for _, id := range taskIDs {
		t, ok := byID[id]
		if !ok {
			continue
		}
		files, err := BtFiles(cfg.ThunderDBPath, id)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.ReceivedSize != 0 || f.FileSize <= 0 {
				continue
			}
			for _, cand := range thunderFileCandidates(t.SavePath, t.Name, f) {
				if seen[cand] {
					continue
				}
				seen[cand] = true
				if !(hasSuffix(cand, ".bt.xltd") || hasSuffix(cand, ".xltd")) {
					continue
				}
				fi, err := os.Stat(cand)
				if err != nil || fi.IsDir() {
					continue
				}
				if err := os.Remove(cand); err == nil {
					freedBytes += fi.Size()
					freed++
				}
			}
		}
	}
	return freedBytes, freed, nil
}

func hasSuffix(s, suf string) bool { return len(s) >= len(suf) && s[len(s)-len(suf):] == suf }

// kickAndFree: stop Thunder, park kick tasks, free zero allocations, restart.
// Platform kill/restart are no-ops on non-Windows (tests never call this).
func kickAndFree(cfg *Config, kickIDs, cat3ZeroIDs []int64) (moved int64, freedBytes int64, freedN int, err error) {
	if err := platformStopThunder(cfg); err != nil {
		return 0, 0, 0, fmt.Errorf("stop thunder: %w", err)
	}
	defer func() { _ = platformStartThunder(cfg) }()
	moved, err = ParkTasks(cfg.ThunderDBPath, kickIDs)
	if err != nil {
		return moved, 0, 0, err
	}
	all := append(append([]int64{}, kickIDs...), cat3ZeroIDs...)
	if len(all) > 400 {
		all = all[:400]
	}
	freedBytes, freedN, err = freeZeroAllocs(cfg, all)
	return moved, freedBytes, freedN, err
}
