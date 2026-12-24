package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	configPath := fs.String("config", "", "config json path (default: thunder-rescue.json next to exe)")
	apply := fs.Bool("apply", false, "perform writes (default dry-run)")
	_ = fs.Parse(os.Args[2:])
	cfg, err := loadConfig(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	qb := newHTTPQBit(cfg)
	st := loadState(cfg.StateFile)

	switch cmd {
	case "status":
		if err := cmdStatus(cfg, qb, st); err != nil {
			fatal(err)
		}
	case "sync":
		if err := cmdSync(cfg, st, *apply); err != nil {
			fatal(err)
		}
	case "organize":
		if err := cmdOrganize(cfg, qb, st, *apply); err != nil {
			fatal(err)
		}
	case "patrol":
		if err := cmdPatrol(cfg, qb, st, *apply); err != nil {
			fatal(err)
		}
	case "daemon":
		cmdDaemon(cfg, qb, st)
	case "version":
		fmt.Println("thunder-rescue 0.1.0 (go, single binary, no VNT)")
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Println(`thunder-rescue — Thunder fragment rescue (Windows, single binary, no extra deps)

Usage: thunder-rescue <command> [--apply] [--config path]

  status     Thunder/NAS/qBit snapshot summary (read-only)
  sync       copy Thunder-complete files to NAS, queue recheck (needs --apply to write)
  organize   verify+splice fragments into NAS files, recheck touched (needs --apply)
  patrol     kick 0-byte tasks, import downloadable replacements, flush rechecks (needs --apply)
  daemon     run sync/patrol/organize loops forever (implies --apply)`)
}

func fatal(err error) { fmt.Fprintln(os.Stderr, "ERR:", err); os.Exit(1) }

func cmdStatus(cfg *Config, qb QBitClient, st *State) error {
	tasks, err := Snapshot(cfg.ThunderDBPath)
	if err != nil {
		return err
	}
	cats := map[string]int{}
	active := 0
	for _, t := range tasks {
		cats[fmt.Sprintf("cat%d/st%d", t.CategoryID, t.Status)]++
		if t.CategoryID == -1 && t.Status == 5 {
			active++
		}
	}
	fmt.Printf("Thunder tasks=%d active_downloading=%d cats=%v\n", len(tasks), active, cats)
	fmt.Printf("State: synced=%d checked=%d pending_recheck=%d dead=%d\n",
		len(st.Synced), len(st.CheckedDone), len(st.PendingRecheck), len(st.DeadList))
	torrents, err := qb.Torrents()
	if err != nil {
		fmt.Println("qBit: ERR", err)
		return nil
	}
	fmt.Printf("qBit torrents=%d\n", len(torrents))
	if dl, err := qb.TransferDlSpeed(); err == nil {
		fmt.Printf("qBit download speed=%.1f MiB/s\n", float64(dl)/1048576)
	}
	return nil
}

func cmdSync(cfg *Config, st *State, apply bool) error {
	tasks, err := Snapshot(cfg.ThunderDBPath)
	if err != nil {
		return err
	}
	stats, err := SyncBack(cfg, st, tasks, !apply)
	if err != nil {
		return err
	}
	fmt.Printf("SYNC apply=%v files=%d bytes=%d xltd_src=%d notfound=%d touched=%d\n",
		apply, stats.SyncedFiles, stats.SyncedBytes, stats.SysFiles, stats.NotFound, len(stats.Touched))
	if apply {
		return st.Save()
	}
	return nil
}

func cmdOrganize(cfg *Config, qb QBitClient, st *State, apply bool) error {
	tasks, err := Snapshot(cfg.ThunderDBPath)
	if err != nil {
		return err
	}
	byHash := map[string]ThunderTask{}
	for _, t := range tasks {
		byHash[lowerHash(t.InfoHash)] = t
	}
	torrents, err := qb.Torrents()
	if err != nil {
		return err
	}
	now := time.Now()
	_ = now
	var touched []string
	totalP := 0
	var totalB int64
	for _, qt := range torrents {
		if qt.Progress < cfg.OrganizeMinProg || qt.Progress >= cfg.OrganizeMaxProg {
			continue
		}
		stats, err := OrganizeTorrent(cfg, qb, qt, byHash, !apply)
		if err != nil {
			continue
		}
		totalP += stats.Pieces
		totalB += stats.Bytes
		for h := range stats.Touched {
			touched = append(touched, h)
		}
	}
	fmt.Printf("ORGANIZE apply=%v pieces=%d bytes=%d touched=%d\n", apply, totalP, totalB, len(touched))
	if apply {
		if len(touched) > 0 {
			if err := qb.Recheck(touched...); err != nil {
				fmt.Println("recheck err:", err)
			}
			for _, h := range touched {
				st.LastRecheckTs[h] = time.Now().Unix()
			}
		}
		fr, err := FlushPendingRechecks(cfg, qb, st, true)
		if err == nil {
			fmt.Printf("FLUSH pending=%d dropped=%d dead=%d rechecked=%d\n", fr.PendingBefore, fr.Dropped, fr.SkippedDead, len(fr.Rechecked))
		}
		return st.Save()
	}
	return nil
}

func cmdPatrol(cfg *Config, qb QBitClient, st *State, apply bool) error {
	tasks, err := Snapshot(cfg.ThunderDBPath)
	if err != nil {
		return err
	}
	kick, activeDL, cat3Zero := analyzeKick(tasks, cfg, time.Now())
	inThunder := map[string]bool{}
	for _, t := range tasks {
		inThunder[lowerHash(t.InfoHash)] = true
	}
	dead := map[string]bool{}
	for h := range st.DeadList {
		dead[h] = true
	}
	fmt.Printf("PATROL apply=%v tasks=%d active=%d kick=%d cat3zero=%d\n", apply, len(tasks), activeDL, len(kick), len(cat3Zero))
	for _, k := range kick {
		fmt.Printf("  kick %s age=%.0fm res=%.1fGiB %s\n", k.Task.InfoHash[:10], k.AgeMin, float64(k.Task.ResourceSize)/1073741824, trunc(k.Task.Name, 40))
	}
	var picked []replacement
	if len(kick) > 0 || activeDL < cfg.PatrolTargetActive {
		torrents, err := qb.Torrents()
		if err != nil {
			return err
		}
		var pool int
		picked, pool = selectReplacements(torrents, inThunder, dead, cfg)
		fmt.Printf("  replace pool=%d picked=%d\n", pool, len(picked))
		for _, p := range picked {
			fmt.Printf("    tier%d %s prog=%.1f%% %.1fGiB\n", p.Tier, p.Hash[:10], p.Prog*100, p.SizeGiB)
		}
	}
	if !apply {
		fmt.Println("PATROL_DRY: no mutation")
		return nil
	}

	// kick phase (kills/restarts Thunder on Windows)
	if len(kick) > 0 || len(cat3Zero) > 0 {
		kickIDs := make([]int64, len(kick))
		for i, k := range kick {
			kickIDs[i] = k.Task.TaskID
			st.DeadList[lowerHash(k.Task.InfoHash)] = map[string]any{"ts": time.Now().Unix(), "name": k.Task.Name, "reason": "0b_age_grace"}
		}
		capIDs := cat3Zero
		if len(capIDs) > 400 {
			capIDs = capIDs[:400]
		}
		moved, freedB, freedN, err := kickAndFree(cfg, kickIDs, capIDs)
		if err != nil {
			return fmt.Errorf("kick: %w", err)
		}
		fmt.Printf("  KICK moved=%d freed=%d files/%d bytes\n", moved, freedN, freedB)
	}
	// import phase
	if cfg.ImportMode == "ui" {
		dir, err := os.MkdirTemp("", "thunder-rescue-import-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		okN := 0
		for _, p := range picked {
			raw, err := qb.ExportTorrent(p.Hash)
			if err != nil {
				fmt.Printf("  import %s export err: %v\n", p.Hash[:10], err)
				continue
			}
			raw, err = InjectTorrentURLs(raw, cfg.TrackerURL, cfg.WebSeedBase)
			if err != nil {
				fmt.Printf("  import %s inject err: %v\n", p.Hash[:10], err)
				continue
			}
			fn := filepath.Join(dir, strings.ToUpper(p.Hash)+".torrent")
			if err := os.WriteFile(fn, raw, 0o644); err != nil {
				continue
			}
			ok, reason := uiImportTorrent(fn)
			fmt.Printf("  import %s ok=%v %s\n", p.Hash[:10], ok, reason)
			if ok {
				okN++
			}
		}
		fmt.Printf("  IMPORT ok=%d/%d\n", okN, len(picked))
	} else if len(picked) > 0 {
		fmt.Printf("  IMPORT skipped (mode=%s)\n", cfg.ImportMode)
	}
	// NAS flush
	fr, err := FlushPendingRechecks(cfg, qb, st, true)
	if err == nil {
		fmt.Printf("  FLUSH pending=%d dropped=%d dead=%d rechecked=%d\n", fr.PendingBefore, fr.Dropped, fr.SkippedDead, len(fr.Rechecked))
	}
	return st.Save()
}

func cmdDaemon(cfg *Config, qb QBitClient, st *State) {
	fmt.Println("DAEMON start (sync/patrol/organize loops; Ctrl+C to stop)")
	nextSync := time.Now()
	nextPatrol := time.Now().Add(2 * time.Minute)
	nextOrganize := time.Now()
	for {
		now := time.Now()
		if !now.Before(nextSync) {
			if err := cmdSync(cfg, st, true); err != nil {
				fmt.Println("sync err:", err)
			}
			nextSync = now.Add(time.Duration(cfg.SyncIntervalMin) * time.Minute)
		}
		if !now.Before(nextPatrol) {
			if err := cmdPatrol(cfg, qb, st, true); err != nil {
				fmt.Println("patrol err:", err)
			}
			nextPatrol = time.Now().Add(time.Duration(cfg.PatrolIntervalMin) * time.Minute)
		}
		if !now.Before(nextOrganize) {
			if err := cmdOrganize(cfg, qb, st, true); err != nil {
				fmt.Println("organize err:", err)
			}
			nextOrganize = time.Now().Add(time.Duration(cfg.OrganizeIntervalMin) * time.Minute)
		}
		time.Sleep(15 * time.Second)
	}
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
