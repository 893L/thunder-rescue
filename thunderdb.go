package main

import (
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type ThunderTask struct {
	TaskID           int64
	Name             string
	CategoryID       int
	Status           int
	CreationTimeMs   int64
	StatusChangeTime int64
	TotalReceive     int64
	ResourceSize     int64
	InfoHash         string // lowercase hex
	SavePath         string
	BtRecvSum        int64
	BtRecvFiles      int
	BtFiles          int
	StartMode        int
}

func (t *ThunderTask) CreationTime() time.Time {
	if t.CreationTimeMs > 1e11 {
		return time.UnixMilli(t.CreationTimeMs)
	}
	return time.Unix(t.CreationTimeMs, 0)
}

func copyDBTrio(src, dstPrefix string) error {
	for _, ext := range []string{"", "-wal", "-shm"} {
		p := src + ext
		if _, err := os.Stat(p); err == nil {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			// retry once on sharing violations (Thunder may hold the file briefly)
			tmpErr := os.WriteFile(dstPrefix+ext, data, 0o644)
			if tmpErr != nil {
				time.Sleep(300 * time.Millisecond)
				tmpErr = os.WriteFile(dstPrefix+ext, data, 0o644)
			}
			if tmpErr != nil {
				return tmpErr
			}
		}
	}
	return nil
}

// Snapshot copies TaskDb (WAL-safe enough: trio copy + retry) and reads all BT tasks.
func Snapshot(dbPath string) ([]ThunderTask, error) {
	dir, err := os.MkdirTemp("", "thunder-rescue-snap-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	dst := filepath.Join(dir, "TaskDb.dat")
	if err := copyDBTrio(dbPath, dst); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dst+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`
		SELECT t.TaskId, COALESCE(t.Name,''), COALESCE(t.CategoryId,0), COALESCE(t.Status,0), COALESCE(t.CreationTime,0), COALESCE(t.StatusChangeTime,0),
		       COALESCE(t.TotalReceiveSize,0), COALESCE(t.ResourceSize,0), LOWER(HEX(b.InfoId)), COALESCE(t.SavePath,''), COALESCE(t.StartMode,0),
		       COALESCE((SELECT SUM(f.ReceivedSize) FROM BtFile f WHERE f.BtTaskId=t.TaskId),0),
		       COALESCE((SELECT COUNT(*) FROM BtFile f WHERE f.BtTaskId=t.TaskId AND f.ReceivedSize>0),0),
		       COALESCE((SELECT COUNT(*) FROM BtFile f WHERE f.BtTaskId=t.TaskId),0)
		FROM TaskBase t JOIN BtTask b ON b.TaskId=t.TaskId WHERE t.Type=2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ThunderTask
	for rows.Next() {
		var t ThunderTask
		var info sql.NullString
		if err := rows.Scan(&t.TaskID, &t.Name, &t.CategoryID, &t.Status, &t.CreationTimeMs,
			&t.StatusChangeTime, &t.TotalReceive, &t.ResourceSize, &info, &t.SavePath, &t.StartMode,
			&t.BtRecvSum, &t.BtRecvFiles, &t.BtFiles); err != nil {
			return nil, err
		}
		t.InfoHash = info.String
		out = append(out, t)
	}
	return out, rows.Err()
}

// BtFileRows returns one task's file rows (for sync/organize source mapping).
type BtFileRow struct {
	FilePath     string
	FileName     string
	FileSize     int64
	FileOffset   int64
	ReceivedSize int64
	Download     int
}

func BtFiles(dbPath string, taskID int64) ([]BtFileRow, error) {
	dir, err := os.MkdirTemp("", "thunder-rescue-snap-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	dst := filepath.Join(dir, "TaskDb.dat")
	if err := copyDBTrio(dbPath, dst); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dst+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT COALESCE(FilePath,''), COALESCE(FileName,''), COALESCE(FileSize,0), COALESCE(FileOffset,0), COALESCE(ReceivedSize,0), COALESCE(Download,0)
		FROM BtFile WHERE BtTaskId=? ORDER BY FileIndex`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BtFileRow
	for rows.Next() {
		var r BtFileRow
		if err := rows.Scan(&r.FilePath, &r.FileName, &r.FileSize, &r.FileOffset, &r.ReceivedSize, &r.Download); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func backupDB(dbPath, suffix string) error {
	for _, ext := range []string{"", "-wal", "-shm"} {
		p := dbPath + ext
		if _, err := os.Stat(p); err == nil {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if err := os.WriteFile(p+suffix, data, 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// ParkTasks moves tasks to CategoryId=3/Status=7/StartMode=0. Caller must have
// stopped Thunder first (same protocol as the Python implementation).
func ParkTasks(dbPath string, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if err := backupDB(dbPath, ".bak-rescue"); err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA wal_checkpoint(FULL)`); err != nil {
		return 0, err
	}
	ph := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		ph[i] = "?"
		args[i] = id
	}
	res, err := db.Exec(fmt.Sprintf(`UPDATE TaskBase SET CategoryId=3, Status=7, StartMode=0
		WHERE TaskId IN (%s) AND CategoryId=-1 AND Status != 8`, strings.Join(ph, ",")), args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := db.Exec(`PRAGMA wal_checkpoint(FULL)`); err != nil {
		return 0, err
	}
	return n, nil
}

// InsertTaskFromTemplate clones an existing task's rows as the template and
// inserts a new BT task. NOTE: field experiments (2026-12-24) showed Thunder
// accepts the rows but does not auto-start such tasks (missing UI-import side
// effects). Kept for the "export rows for inspection" path; the supported
// import mode is "ui". Caller must stop Thunder first.
func InsertTaskFromTemplate(dbPath string, meta *TorrentMeta, savePath, tracker string) (int64, error) {
	if err := backupDB(dbPath, ".bak-rescue"); err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA wal_checkpoint(FULL)`); err != nil {
		return 0, err
	}
	// template: most recent active downloading task
	var tmplID int64
	err = db.QueryRow(`SELECT TaskId FROM TaskBase WHERE Type=2 AND CategoryId=-1 AND Status=5 ORDER BY CreationTime DESC LIMIT 1`).Scan(&tmplID)
	if err != nil {
		return 0, fmt.Errorf("no template task: %w", err)
	}
	colsOf := func(tbl string) ([]string, error) {
		rows, err := db.Query(fmt.Sprintf(`SELECT * FROM %s WHERE TaskId=? LIMIT 0`, tbl))
		if err != nil { // BtFile keyed differently; handled by caller sites
			return nil, err
		}
		defer rows.Close()
		c, _ := rows.Columns()
		return c, nil
	}
	readRow := func(tbl string, id int64) (map[string]any, []string, error) {
		cols, err := colsOf(tbl)
		if err != nil {
			return nil, nil, err
		}
		ph := make([]string, len(cols))
		ptrs := make([]any, len(cols))
		for i := range cols {
			ph[i] = "?"
			ptrs[i] = new(any)
		}
		_ = ph
		row := db.QueryRow(fmt.Sprintf(`SELECT %s FROM %s WHERE TaskId=?`, strings.Join(quoteCols(cols), ","), tbl), id)
		vals := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := row.Scan(dest...); err != nil {
			return nil, nil, err
		}
		m := map[string]any{}
		for i, c := range cols {
			m[c] = vals[i]
		}
		return m, cols, nil
	}
	base, baseCols, err := readRow("TaskBase", tmplID)
	if err != nil {
		return 0, err
	}
	bt, btCols, err := readRow("BtTask", tmplID)
	if err != nil {
		return 0, err
	}
	var maxTID, maxFID int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(TaskId),0) FROM TaskBase`).Scan(&maxTID); err != nil {
		return 0, err
	}
	if err := db.QueryRow(`SELECT COALESCE(MAX(BtFileId),0) FROM BtFile`).Scan(&maxFID); err != nil {
		return 0, err
	}
	tmplFile := map[string]any{}
	{
		cols, err := db.Query(`SELECT * FROM BtFile WHERE BtTaskId=? LIMIT 0`, tmplID)
		if err != nil {
			return 0, err
		}
		fcols, _ := cols.Columns()
		cols.Close()
		vals := make([]any, len(fcols))
		dest := make([]any, len(fcols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		row := db.QueryRow(fmt.Sprintf(`SELECT %s FROM BtFile WHERE BtTaskId=? LIMIT 1`, strings.Join(quoteCols(fcols), ",")), tmplID)
		if err := row.Scan(dest...); err != nil {
			return 0, err
		}
		for i, c := range fcols {
			tmplFile[c] = vals[i]
		}
		_ = btCols
	}
	newTID := maxTID + 777001
	nowMs := time.Now().UnixMilli()
	infoBytes, _ := hex.DecodeString(meta.InfoHash)
	total := meta.TotalSize
	set := func(m map[string]any, k string, v any) {
		if _, ok := m[k]; ok {
			m[k] = v
		}
	}
	set(base, "TaskId", newTID)
	set(base, "Type", int64(2))
	set(base, "Status", int64(5))
	set(base, "StartMode", int64(1))
	set(base, "StatusChangeTime", int64(0))
	set(base, "CreationTime", nowMs)
	set(base, "SavePath", savePath)
	set(base, "Name", meta.Name)
	set(base, "ResourceSize", total)
	set(base, "Url", "magnet:?xt=urn:btih:"+strings.ToUpper(meta.InfoHash))
	set(base, "CategoryId", int64(-1))
	set(base, "CreationRequestType", int64(0))
	set(base, "TotalReceiveSize", int64(0))
	set(base, "TotalSendSize", int64(0))
	set(base, "TotalReceiveValidSize", int64(0))
	set(base, "TotalUploadSize", int64(0))
	set(base, "CompletionTime", int64(0))
	set(base, "DownloadingPeriod", int64(0))
	set(base, "UserData", []byte{})
	set(base, "Cid", []byte{})
	set(base, "Gcid", []byte{})
	set(base, "OriginReceiveSize", int64(0))
	set(base, "P2sReceiveSize", int64(0))
	set(base, "OfflineReceiveSize", int64(0))
	set(base, "P2pReceiveSize", int64(0))
	set(bt, "TaskId", newTID)
	set(bt, "InfoId", infoBytes)
	set(bt, "Tracker", tracker)
	set(bt, "DisplayName", meta.Name)
	set(bt, "DownloadFileOrderData", []byte{})
	set(bt, "SeedFile", "") // caller fills seed path if db-import used
	insert := func(tbl string, cols []string, m map[string]any) error {
		ph := make([]string, len(cols))
		args := make([]any, len(cols))
		for i, c := range cols {
			ph[i] = "?"
			args[i] = m[c]
		}
		_, err := db.Exec(fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`, tbl, strings.Join(quoteCols(cols), ","), strings.Join(ph, ",")), args...)
		return err
	}
	if err := insert("TaskBase", baseCols, base); err != nil {
		return 0, err
	}
	if err := insert("BtTask", btCols, bt); err != nil {
		return 0, err
	}
	fcols := make([]string, 0, len(tmplFile))
	for c := range tmplFile {
		fcols = append(fcols, c)
	}
	sortCols(fcols)
	off := int64(0)
	for i, f := range meta.Files {
		row := map[string]any{}
		for k, v := range tmplFile {
			row[k] = v
		}
		parts := strings.Split(f.Path, "/")
		set(row, "BtFileId", maxFID+1+int64(i))
		set(row, "BtTaskId", newTID)
		set(row, "Status", int64(0))
		set(row, "FileIndex", int64(i))
		set(row, "Visible", int64(1))
		set(row, "Download", int64(1))
		if len(parts) > 1 {
			set(row, "FilePath", strings.Join(parts[:len(parts)-1], "/"))
		} else {
			set(row, "FilePath", "")
		}
		set(row, "FileName", parts[len(parts)-1])
		set(row, "FileSize", f.Size)
		set(row, "FileOffset", off)
		set(row, "ReceivedSize", int64(0))
		off += f.Size
		if err := insert("BtFile", fcols, row); err != nil {
			return 0, err
		}
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(FULL)`); err != nil {
		return 0, err
	}
	return newTID, nil
}

func quoteCols(cols []string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = `"` + c + `"`
	}
	return out
}

func sortCols(cols []string) {
	// stable order not required for correctness; keep deterministic for tests
	for i := 1; i < len(cols); i++ {
		for j := i; j > 0 && cols[j] < cols[j-1]; j-- {
			cols[j], cols[j-1] = cols[j-1], cols[j]
		}
	}
}
