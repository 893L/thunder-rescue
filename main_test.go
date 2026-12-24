package main

import (
	"bytes"
	"crypto/sha1"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func buildTorrent(t *testing.T, name string, files []TorrentFileEntry, pieceLen int64, contents [][]byte) ([]byte, *TorrentMeta) {
	var total []byte
	for _, c := range contents {
		total = append(total, c...)
	}
	var pieces [][]byte
	for i := 0; i < len(total); i += int(pieceLen) {
		end := i + int(pieceLen)
		if end > len(total) {
			end = len(total)
		}
		sum := sha1.Sum(total[i:end])
		pieces = append(pieces, sum[:])
	}
	info := map[string]any{
		"name":         []byte(name),
		"piece length": pieceLen,
		"pieces":       bytes.Join(pieces, nil),
	}
	if len(files) == 1 {
		info["length"] = files[0].Size
	} else {
		var fl []any
		for _, f := range files {
			var parts []any
			for _, p := range strings.Split(f.Path, "/") {
				parts = append(parts, []byte(p))
			}
			fl = append(fl, map[string]any{"length": f.Size, "path": parts})
		}
		info["files"] = fl
	}
	root := map[string]any{"announce": []byte("http://tracker.example/announce"), "info": info}
	var buf bytes.Buffer
	encodeBenc(&buf, root)
	meta, err := ParseTorrent(buf.Bytes())
	if err != nil {
		t.Fatalf("parse synthetic: %v", err)
	}
	return buf.Bytes(), meta
}

type fakeQBit struct {
	meta      *TorrentMeta
	raw       []byte
	states    []int
	torrents  []QBitTorrent
	rechecked []string
}

func (f *fakeQBit) Torrents() ([]QBitTorrent, error)          { return f.torrents, nil }
func (f *fakeQBit) ExportTorrent(h string) ([]byte, error)    { return f.raw, nil }
func (f *fakeQBit) TorrentFiles(h string) ([]QBitFile, error) { return nil, nil }
func (f *fakeQBit) PieceStates(h string) ([]int, error)       { return f.states, nil }
func (f *fakeQBit) Recheck(hs ...string) error                { f.rechecked = append(f.rechecked, hs...); return nil }
func (f *fakeQBit) TransferDlSpeed() (int64, error)           { return 0, nil }

func patternBytes(seed byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i%251)
	}
	return b
}

func TestParseAndInject(t *testing.T) {
	raw, meta := buildTorrent(t, "rootdir", []TorrentFileEntry{{Path: "a.bin", Size: 20000}, {Path: "sub/b.bin", Size: 20000}}, 16384,
		[][]byte{patternBytes(1, 20000), patternBytes(2, 20000)})
	if len(meta.Files) != 2 || meta.TotalSize != 40000 {
		t.Fatalf("meta files %+v", meta)
	}
	out, err := InjectTorrentURLs(raw, "http://10.26.0.2:19000/announce", "http://10.26.0.2:19001/")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := ParseTorrent(out)
	if err != nil {
		t.Fatal(err)
	}
	if m2.InfoHash != meta.InfoHash {
		t.Fatalf("infohash changed: %s vs %s", m2.InfoHash, meta.InfoHash)
	}
	if m2.Announce != "http://10.26.0.2:19000/announce" {
		t.Fatalf("announce=%q", m2.Announce)
	}
}

func makeFixtureDB(t *testing.T, dir string) string {
	path := filepath.Join(dir, "TaskDb.dat")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE TaskBase(TaskId BIGINT PRIMARY KEY,Type INT,Status INT,StatusChangeTime BIGINT,SavePath NVARCHAR,TotalReceiveSize BIGINT,TotalSendSize BIGINT,TotalReceiveValidSize BIGINT,TotalUploadSize BIGINT,CreationTime BIGINT,FileCreated INT,CompletionTime BIGINT,DownloadingPeriod BIGINT,RemovingToRecycleTime BIGINT,FailureErrorCode INT,Url NVARCHAR,ReferenceUrl NVARCHAR,ResourceSize BIGINT,Name NVARCHAR,Cid BLOB,Gcid BLOB,ResourceQueryCid BIGINT,UserData BLOB,PlayPosition INT,Duration INT,Description NVARCHAR,CategoryId INT,CreationRequestType INT,StartMode INT,NamingType INT,StatisticsReferenceUrl NVARCHAR,UserRead INT,FileSafetyFlag INT,Playable INT,BlockInfo BLOB,OpenOnComplete INT,SpecialType INT,Proxy BLOB,OriginReceiveSize BIGINT,P2pReceiveSize BIGINT,P2sReceiveSize BIGINT,OfflineReceiveSize BIGINT,VipReceiveSize BIGINT,VipResourceEnableNecessary INT,ConsumedVipSize BIGINT,Forbidden INT,OptionalChannelDataSize BLOB,OwnerProductId INT,UrlCodePage INT,ReferenceUrlCodePage INT,StatisticsReferenceUrlCodePage INT,GroupTaskId BIGINT,DownloadSubTask INT,TagValue INT,InnerNatReceiveSize BIGINT,AdditionFlag INT,ProductInfo NVARCHAR,Origin NVARCHAR,FreeDcdnReceiveSize BIGINT)`,
		`CREATE TABLE BtTask(TaskId BIGINT PRIMARY KEY,SeedFile NVARCHAR,InfoId BLOB,DownloadFileOrderData BLOB,Tracker NVARCHAR,DisplayName NVARCHAR)`,
		`CREATE TABLE BtFile(BtFileId INTEGER PRIMARY KEY,BtTaskId BIGINT,Status INT,FileIndex INT,Visible INT,Download INT,FilePath NVARCHAR,FileName NVARCHAR,FileSize BIGINT,FileOffset BIGINT,ReceivedSize BIGINT)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	nowMs := time.Now().Add(-2 * time.Hour).UnixMilli()
	if _, err := db.Exec(`INSERT INTO TaskBase(TaskId,Type,Status,SavePath,TotalReceiveSize,CreationTime,ResourceSize,Name,CategoryId,StartMode)
		VALUES(1,2,5,'E:\thunder',0,?,5000,'taskone',-1,0)`, nowMs); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO BtTask VALUES(1,'',X'00112233445566778899aabbccddeeff00112233',X'','http://t/announce','taskone')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO BtFile VALUES(10,1,0,0,1,1,'','done.bin',5000,0,5000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO BtFile VALUES(11,1,0,1,1,1,'sub','part.bin',7000,5000,0)`); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSnapshotSyncPark(t *testing.T) {
	dir := t.TempDir()
	thunderDir := filepath.Join(dir, "thunder")
	nasDir := filepath.Join(dir, "nas")
	os.MkdirAll(filepath.Join(thunderDir, "taskone"), 0o755)
	os.MkdirAll(nasDir, 0o755)
	dbPath := makeFixtureDB(t, dir)
	// done.bin exists only as padded .bt.xltd on Thunder side
	content := patternBytes(7, 5000)
	padded := append(append([]byte{}, content...), bytes.Repeat([]byte{0}, int(ceil4096(5000)-5000))...)
	os.WriteFile(filepath.Join(thunderDir, "taskone", "done.bin.bt.xltd"), padded, 0o644)

	cfg := defaultConfig()
	cfg.ThunderDBPath = dbPath
	cfg.NASShare = nasDir
	tasks, err := Snapshot(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].InfoHash[:4] != "0011" {
		t.Fatalf("snapshot %+v", tasks)
	}
	// point task SavePath at our thunder dir via files: fixture says E:\thunder; rewrite rows
	db, _ := sql.Open("sqlite", dbPath)
	db.Exec(`UPDATE TaskBase SET SavePath=?`, thunderDir)
	db.Close()
	tasks, _ = Snapshot(dbPath)

	st := loadState(filepath.Join(dir, "state.json"))
	stats, err := SyncBack(cfg, st, tasks, false)
	if err != nil {
		t.Fatal(err)
	}
	if stats.SyncedFiles != 1 || stats.SysFiles != 1 {
		t.Fatalf("sync stats %+v", stats)
	}
	got, err := os.ReadFile(filepath.Join(nasDir, "taskone", "done.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("synced content mismatch len=%d", len(got))
	}
	if _, ok := st.PendingRecheck[tasks[0].InfoHash]; !ok {
		t.Fatalf("pending not queued: %+v", st.PendingRecheck)
	}

	// zero-age kick: task created 2h ago, zero recv overall? this task has BtRecvSum=5000 so not zero; park manually
	n, err := ParkTasks(dbPath, []int64{1})
	if err != nil || n != 1 {
		t.Fatalf("park n=%d err=%v", n, err)
	}
	tasks2, _ := Snapshot(dbPath)
	if tasks2[0].CategoryID != 3 || tasks2[0].Status != 7 {
		t.Fatalf("after park %+v", tasks2[0])
	}
}

func TestOrganizeAssembly(t *testing.T) {
	dir := t.TempDir()
	nasDir := filepath.Join(dir, "nas")
	thunderDir := filepath.Join(dir, "thunder")
	contentA := patternBytes(11, 20000)
	contentB := patternBytes(22, 20000)
	raw, meta := buildTorrent(t, "rootdir", []TorrentFileEntry{{Path: "a.bin", Size: 20000}, {Path: "b.bin", Size: 20000}}, 16384,
		[][]byte{contentA, contentB})
	hash := meta.InfoHash
	// NAS: a.bin complete, b.bin absent. Thunder: b.bin.bt.xltd padded complete.
	os.MkdirAll(filepath.Join(nasDir, "rootdir"), 0o755)
	os.WriteFile(filepath.Join(nasDir, "rootdir", "a.bin"), contentA, 0o644)
	os.MkdirAll(filepath.Join(thunderDir, "rootdir"), 0o755)
	paddedB := append(append([]byte{}, contentB...), bytes.Repeat([]byte{0}, int(ceil4096(20000)-20000))...)
	os.WriteFile(filepath.Join(thunderDir, "rootdir", "b.bin.bt.xltd"), paddedB, 0o644)

	states := make([]int, len(meta.Pieces)) // all missing initially
	fake := &fakeQBit{meta: meta, raw: raw, states: states}
	qt := QBitTorrent{Hash: hash, Progress: 0.5}
	tt := ThunderTask{TaskID: 99, Name: "rootdir", InfoHash: hash, SavePath: thunderDir}
	cfg := defaultConfig()
	cfg.NASShare = nasDir
	cfg.OrganizeMaxPieces = 100
	stats, err := OrganizeTorrent(cfg, fake, qt, map[string]ThunderTask{hash: tt}, false)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pieces != len(meta.Pieces) {
		t.Fatalf("pieces=%d want %d stats=%+v", stats.Pieces, len(meta.Pieces), stats)
	}
	gotB, err := os.ReadFile(filepath.Join(nasDir, "rootdir", "b.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotB, contentB) {
		t.Fatal("b.bin content mismatch")
	}
	gotA, _ := os.ReadFile(filepath.Join(nasDir, "rootdir", "a.bin"))
	if !bytes.Equal(gotA, contentA) {
		t.Fatal("a.bin corrupted")
	}
}

func TestPatrolLogic(t *testing.T) {
	cfg := defaultConfig()
	now := time.Now()
	old := now.Add(-2 * time.Hour).UnixMilli()
	tasks := []ThunderTask{
		{TaskID: 1, CategoryID: -1, Status: 5, TotalReceive: 0, BtRecvSum: 0, CreationTimeMs: old, InfoHash: "aaaa"},
		{TaskID: 2, CategoryID: -1, Status: 5, TotalReceive: 100, BtRecvSum: 100, CreationTimeMs: old, InfoHash: "bbbb"},
		{TaskID: 3, CategoryID: 3, Status: 7, TotalReceive: 0, BtRecvSum: 0, CreationTimeMs: old, InfoHash: "cccc"},
	}
	kick, active, cat3 := analyzeKick(tasks, cfg, now)
	if len(kick) != 1 || kick[0].Task.TaskID != 1 || active != 2 || len(cat3) != 1 {
		t.Fatalf("kick=%+v active=%d cat3=%v", kick, active, cat3)
	}
	torrs := []QBitTorrent{
		{Hash: "AAAA", Progress: 0.5, Size: 5 << 30, State: "queuedDL", NumComplete: 1},
		{Hash: "bbbb", Progress: 0.9, Size: 1 << 30, State: "queuedDL"},
		{Hash: "cccc", Progress: 0.1, Size: 1 << 30, State: "queuedDL", Availability: 1.5},
		{Hash: "dddd", Progress: 1.0, Size: 1 << 30, State: "uploading"},
	}
	picked, pool := selectReplacements(torrs, map[string]bool{"bbbb": true}, map[string]bool{}, cfg)
	if pool != 2 || len(picked) != 2 || picked[0].Hash != "aaaa" {
		t.Fatalf("picked=%+v pool=%d", picked, pool)
	}
}

func TestQBitLoginFlow(t *testing.T) {
	var sawLogin, sawCookie bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			sawLogin = true
			_ = r.ParseForm()
			if r.Form.Get("username") == "admin" && r.Form.Get("password") == "secret" {
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "abc123", Path: "/"})
				w.WriteHeader(204)
				return
			}
			w.WriteHeader(403)
		case "/api/v2/torrents/info":
			if c, err := r.Cookie("SID"); err == nil && c.Value == "abc123" {
				sawCookie = true
			}
			w.Write([]byte(`[{"hash":"AA","progress":0.5}]`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	cfg := defaultConfig()
	cfg.QBitURL = srv.URL
	cfg.QBitUser = "admin"
	cfg.QBitPass = "secret"
	qb := newHTTPQBit(cfg)
	torrs, err := qb.Torrents()
	if err != nil {
		t.Fatal(err)
	}
	if !sawLogin || !sawCookie || len(torrs) != 1 {
		t.Fatalf("login=%v cookie=%v torrs=%v", sawLogin, sawCookie, torrs)
	}
	// second call reuses session (no re-login needed for correctness either way)
	if _, err := qb.Torrents(); err != nil {
		t.Fatal(err)
	}
}
