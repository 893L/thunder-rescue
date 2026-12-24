package main

import (
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// joinWin joins a Windows-style relative path (may contain '/') onto root.
func joinRel(root, rel string) string {
	if rel == "" {
		return filepath.Clean(root)
	}
	parts := strings.Split(strings.ReplaceAll(rel, "\\", "/"), "/")
	elems := append([]string{root}, parts...)
	return filepath.Clean(filepath.Join(elems...))
}

func ceil4096(n int64) int64 { return (n + 4095) / 4096 * 4096 }

// thunderFileCandidates returns candidate on-disk paths for a task file, in
// preference order: plain name, .bt.xltd, .xltd (with/without task-name dir,
// with/without FilePath subdir) — same variants the Python version probes.
func thunderFileCandidates(savePath, taskName string, f BtFileRow) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	roots := []string{}
	if f.FilePath != "" {
		roots = append(roots, joinRel(joinRel(savePath, taskName), f.FilePath), joinRel(savePath, f.FilePath))
	}
	roots = append(roots, joinRel(savePath, taskName), filepath.Clean(savePath))
	for _, root := range roots {
		add(filepath.Join(root, f.FileName))
	}
	for _, root := range roots {
		add(filepath.Join(root, f.FileName+".bt.xltd"))
		add(filepath.Join(root, f.FileName+".xltd"))
	}
	return out
}

// copyFirstN copies exactly the first n bytes from src to dst (truncate pad).
func copyFirstN(src, dst string, n int64) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = io.CopyN(out, in, n)
	cerr := out.Close()
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if cerr != nil {
		os.Remove(tmp)
		return cerr
	}
	return os.Rename(tmp, dst)
}

func isMD5Name(name string) bool {
	if len(name) != 32 {
		return false
	}
	for _, c := range name {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func md5File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type syncStats struct {
	SyncedFiles int
	SyncedBytes int64
	SysFiles    int // .xltd-suffixed sources used
	NotFound    int
	Touched     map[string]bool
}

// SyncBack copies Thunder-complete files (BtFile ReceivedSize>=FileSize) to NAS.
func SyncBack(cfg *Config, st *State, tasks []ThunderTask, dryRun bool) (*syncStats, error) {
	stats := &syncStats{Touched: map[string]bool{}}
	fileCache := map[int64][]BtFileRow{}
	for _, t := range tasks {
		if t.InfoHash == "" {
			continue
		}
		files, ok := fileCache[t.TaskID]
		if !ok {
			var err error
			files, err = BtFiles(cfg.ThunderDBPath, t.TaskID)
			if err != nil {
				continue
			}
			fileCache[t.TaskID] = files
		}
		for _, f := range files {
			if f.FileSize <= 0 || f.ReceivedSize < f.FileSize {
				continue
			}
			taskName := t.Name
			rel := f.FileName
			if f.FilePath != "" {
				rel = f.FilePath + "/" + f.FileName
			}
			dest := joinRel(cfg.NASShare, filepath.Join(taskName, rel))
			// already synced? (state keyed by dest path)
			if sz, ok := st.Synced[dest]; ok && sz == f.FileSize {
				if fi, err := os.Stat(dest); err == nil && fi.Size() == f.FileSize {
					continue
				}
			} else if fi, err := os.Stat(dest); err == nil && fi.Size() == f.FileSize {
				st.Synced[dest] = f.FileSize
				continue
			}
			// locate source
			var src string
			suffixed := false
			for _, cand := range thunderFileCandidates(t.SavePath, taskName, f) {
				fi, err := os.Stat(cand)
				if err != nil || fi.IsDir() {
					continue
				}
				isSuf := strings.HasSuffix(cand, ".bt.xltd") || strings.HasSuffix(cand, ".xltd")
				if isSuf {
					if fi.Size() >= f.FileSize && fi.Size() <= ceil4096(f.FileSize) {
						src = cand
						suffixed = true
						break
					}
				} else if fi.Size() == f.FileSize {
					src = cand
					break
				}
			}
			if src == "" {
				stats.NotFound++
				continue
			}
			if dryRun {
				stats.SyncedFiles++
				stats.SyncedBytes += f.FileSize
				continue
			}
			if err := copyFirstN(src, dest, f.FileSize); err != nil {
				return stats, fmt.Errorf("copy %s: %w", src, err)
			}
			if suffixed {
				stats.SysFiles++
			}
			st.Synced[dest] = f.FileSize
			stats.SyncedFiles++
			stats.SyncedBytes += f.FileSize
			if !stats.Touched[t.InfoHash] {
				stats.Touched[t.InfoHash] = true
				st.TouchPending(t.InfoHash)
			}
		}
	}
	return stats, nil
}

// --- Organize (fragscan A/B/C unified segment assembly) ---

type segRef struct {
	FileIdx  int
	FileOff  int64 // offset within file
	PieceOff int64 // offset within piece
	Length   int64
}

type organizeStats struct {
	Torrents int
	Pieces   int
	Bytes    int64
	MD5Files int
	Touched  map[string]bool
}

func writeAtFile(path string, off int64, data []byte, fullSize int64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Size() < fullSize {
		if err := f.Truncate(fullSize); err != nil {
			return err
		}
	}
	_, err = f.WriteAt(data, off)
	return err
}

func readRange(path string, off, n int64) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	buf := make([]byte, n)
	got, err := f.ReadAt(buf, off)
	if err != nil && got < int(n) {
		return nil, false
	}
	return buf, true
}

// OrganizeTorrent tries to complete missing pieces of one torrent by
// assembling verified pieces from NAS + Thunder fragment sources, plus
// whole-file MD5 (32-hex name) copies. Writes only SHA-1/MD5-verified data.
func OrganizeTorrent(cfg *Config, qb QBitClient, qt QBitTorrent, tasksByHash map[string]ThunderTask, dryRun bool) (*organizeStats, error) {
	stats := &organizeStats{Touched: map[string]bool{}}
	raw, err := qb.ExportTorrent(qt.Hash)
	if err != nil {
		return stats, err
	}
	meta, err := ParseTorrent(raw)
	if err != nil {
		return stats, err
	}
	if meta.InfoHash != strings.ToLower(qt.Hash) {
		return stats, fmt.Errorf("infohash mismatch %s vs %s", meta.InfoHash, qt.Hash)
	}
	states, err := qb.PieceStates(qt.Hash)
	if err != nil {
		return stats, err
	}
	tt := tasksByHash[strings.ToLower(qt.Hash)]
	multi := len(meta.Files) > 1 || (len(meta.Files) == 1 && strings.Contains(meta.Files[0].Path, "/"))
	// file layout
	type flayout struct {
		metaIdx      int
		globalOff    int64
		size         int64
		nasPath      string
		thunderPaths []string
		thunderSize  int64
	}
	var layout []flayout
	off := int64(0)
	for i, mf := range meta.Files {
		nasRel := mf.Path
		if multi && !strings.Contains(mf.Path, "/") {
			// single component in multi torrent: root dir is torrent name
			nasRel = meta.Name + "/" + mf.Path
		} else if multi {
			nasRel = meta.Name + "/" + mf.Path
		}
		lo := flayout{metaIdx: i, globalOff: off, size: mf.Size, nasPath: joinRel(cfg.NASShare, nasRel)}
		if tt.InfoHash != "" {
			parts := strings.Split(mf.Path, "/")
			bf := BtFileRow{FileName: parts[len(parts)-1], FileSize: mf.Size}
			if len(parts) > 1 {
				bf.FilePath = strings.Join(parts[:len(parts)-1], "/")
			}
			lo.thunderPaths = thunderFileCandidates(tt.SavePath, tt.Name, bf)
		}
		layout = append(layout, lo)
		off += mf.Size
	}
	// Path B: whole-file MD5 by 32-hex filename from Thunder sources
	for _, lo := range layout {
		base := filepath.Base(lo.nasPath)
		if !isMD5Name(base) {
			continue
		}
		if fi, err := os.Stat(lo.nasPath); err == nil && fi.Size() == lo.size {
			if sum, err := md5File(lo.nasPath); err == nil && strings.EqualFold(sum, base) {
				continue
			}
		}
		for _, cand := range lo.thunderPaths {
			fi, err := os.Stat(cand)
			if err != nil {
				continue
			}
			suf := strings.HasSuffix(cand, ".bt.xltd") || strings.HasSuffix(cand, ".xltd")
			if suf {
				if fi.Size() < lo.size || fi.Size() > ceil4096(lo.size) {
					continue
				}
			} else if fi.Size() != lo.size {
				continue
			}
			if dryRun {
				stats.MD5Files++
				break
			}
			if err := copyFirstN(cand, lo.nasPath, lo.size); err != nil {
				continue
			}
			sum, err := md5File(lo.nasPath)
			if err != nil || !strings.EqualFold(sum, base) {
				os.Remove(lo.nasPath)
				continue
			}
			stats.MD5Files++
			stats.Touched[strings.ToLower(qt.Hash)] = true
			break
		}
	}
	// Path A/C: piece assembly
	pl := meta.PieceLength
	if pl <= 0 {
		return stats, nil
	}
	missing := 0
	for _, s := range states {
		if s == 0 {
			missing++
		}
	}
	if missing == 0 || missing > cfg.OrganizeMaxPieces {
		return stats, nil
	}
	stats.Torrents++
	for pIdx, state := range states {
		if state != 0 {
			continue
		}
		if pIdx >= len(meta.Pieces) {
			break
		}
		pieceStart := int64(pIdx) * pl
		pieceLen := pl
		if pieceStart+pieceLen > meta.TotalSize {
			pieceLen = meta.TotalSize - pieceStart
		}
		// segments
		var segs []segRef
		for li, lo := range layout {
			loEnd := lo.globalOff + lo.size
			if loEnd <= pieceStart || lo.globalOff >= pieceStart+pieceLen {
				continue
			}
			s0 := max64(pieceStart, lo.globalOff)
			e0 := min64(pieceStart+pieceLen, loEnd)
			segs = append(segs, segRef{FileIdx: li, FileOff: s0 - lo.globalOff, PieceOff: s0 - pieceStart, Length: e0 - s0})
		}
		if len(segs) == 0 {
			continue
		}
		// candidate bytes per segment: NAS first, then Thunder variants
		type candSet struct{ options [][]byte }
		sets := make([]candSet, len(segs))
		feasible := true
		for si, sg := range segs {
			lo := layout[sg.FileIdx]
			seen := map[string]bool{}
			var opts [][]byte
			addOpt := func(b []byte) {
				k := string(b)
				if !seen[k] {
					seen[k] = true
					opts = append(opts, b)
				}
			}
			if b, ok := readRange(lo.nasPath, sg.FileOff, sg.Length); ok {
				addOpt(b)
			}
			for _, cand := range lo.thunderPaths {
				if b, ok := readRange(cand, sg.FileOff, sg.Length); ok {
					addOpt(b)
				}
			}
			if len(opts) == 0 {
				feasible = false
				break
			}
			sets[si] = candSet{options: opts}
		}
		if !feasible {
			continue
		}
		// enumerate combos (cap 64)
		combos := [][]int{{}}
		for si := range segs {
			var next [][]int
			for _, c := range combos {
				for oi := range sets[si].options {
					nc := append(append([]int{}, c...), oi)
					next = append(next, nc)
					if len(next) >= 64 {
						break
					}
				}
				if len(next) >= 64 {
					break
				}
			}
			combos = next
		}
		found := false
		var chosen []int
		for _, combo := range combos {
			buf := make([]byte, pieceLen)
			for si, sg := range segs {
				copy(buf[sg.PieceOff:], sets[si].options[combo[si]])
			}
			sum := sha1.Sum(buf)
			if string(sum[:]) == string(meta.Pieces[pIdx]) {
				found = true
				chosen = combo
				break
			}
		}
		if !found {
			continue
		}
		if dryRun {
			stats.Pieces++
			stats.Bytes += pieceLen
			continue
		}
		for si, sg := range segs {
			lo := layout[sg.FileIdx]
			data := sets[si].options[chosen[si]]
			if err := writeAtFile(lo.nasPath, sg.FileOff, data, lo.size); err == nil {
				stats.Touched[strings.ToLower(qt.Hash)] = true
			}
		}
		stats.Pieces++
		stats.Bytes += pieceLen
	}
	_ = time.Now
	return stats, nil
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
