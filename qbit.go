package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

type QBitTorrent struct {
	Hash         string  `json:"hash"`
	Name         string  `json:"name"`
	Progress     float64 `json:"progress"`
	State        string  `json:"state"`
	Size         int64   `json:"size"`
	AmountLeft   int64   `json:"amount_left"`
	Downloaded   int64   `json:"downloaded"`
	Dlspeed      int64   `json:"dlspeed"`
	NumSeeds     int     `json:"num_seeds"`
	NumComplete  int     `json:"num_complete"`
	Availability float64 `json:"availability"`
	Tags         string  `json:"tags"`
}

type QBitFile struct {
	Index    int     `json:"index"`
	Name     string  `json:"name"` // relative path inside torrent content root
	Size     int64   `json:"size"`
	Progress float64 `json:"progress"`
	Priority int     `json:"priority"`
}

type QBitClient interface {
	Torrents() ([]QBitTorrent, error)
	ExportTorrent(hash string) ([]byte, error)
	TorrentFiles(hash string) ([]QBitFile, error)
	PieceStates(hash string) ([]int, error)
	Recheck(hashes ...string) error
	TransferDlSpeed() (int64, error)
}

type httpQBit struct {
	base     string
	user     string
	pass     string
	hc       *http.Client
	loggedIn atomic.Bool
}

func newHTTPQBit(cfg *Config) *httpQBit {
	jar, _ := cookiejar.New(nil)
	return &httpQBit{
		base: strings.TrimRight(cfg.QBitURL, "/"),
		user: cfg.QBitUser, pass: cfg.QBitPass,
		hc: &http.Client{Timeout: 120 * time.Second, Jar: jar},
	}
}

// ensureLogin performs the standard qBit WebUI session login
// (POST /api/v2/auth/login, form username/password -> SID cookie via jar).
// No-op when no credentials are configured (e.g. localhost bypass).
func (q *httpQBit) ensureLogin() error {
	if q.user == "" || q.loggedIn.Load() {
		return nil
	}
	form := url.Values{"username": {q.user}, "password": {q.pass}}
	req, err := http.NewRequest("POST", q.base+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := q.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 && resp.StatusCode != 204 {
		return fmt.Errorf("qbit login: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	// qBit returns "Ok." on success; anything else means bad credentials
	if !strings.Contains(string(body), "Ok") && resp.StatusCode == 200 {
		return fmt.Errorf("qbit login rejected: %s", strings.TrimSpace(string(body)))
	}
	q.loggedIn.Store(true)
	return nil
}

func (q *httpQBit) newReq(method, url string, body io.Reader) (*http.Request, error) {
	if err := q.ensureLogin(); err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, err
	}
	if q.user != "" {
		req.SetBasicAuth(q.user, q.pass) // harmless extra; cookie does the real work
	}
	return req, nil
}

func (q *httpQBit) get(path string, out any) error {
	req, err := q.newReq("GET", q.base+path, nil)
	if err != nil {
		return err
	}
	resp, err := q.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("qbit GET %s: %s: %s", path, resp.Status, strings.TrimSpace(string(b))[:min(200, len(b))])
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (q *httpQBit) Torrents() ([]QBitTorrent, error) {
	var out []QBitTorrent
	err := q.get("/api/v2/torrents/info", &out)
	return out, err
}

func (q *httpQBit) ExportTorrent(hash string) ([]byte, error) {
	u := q.base + "/api/v2/torrents/export?hash=" + url.QueryEscape(hash)
	req, err := q.newReq("GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := q.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("export %s: %s", hash[:10], resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func (q *httpQBit) TorrentFiles(hash string) ([]QBitFile, error) {
	var out []QBitFile
	err := q.get("/api/v2/torrents/files?hash="+url.QueryEscape(hash), &out)
	return out, err
}

func (q *httpQBit) PieceStates(hash string) ([]int, error) {
	var out []int
	err := q.get("/api/v2/torrents/pieceStates?hash="+url.QueryEscape(hash), &out)
	return out, err
}

func (q *httpQBit) Recheck(hashes ...string) error {
	if len(hashes) == 0 {
		return nil
	}
	form := url.Values{"hashes": {strings.Join(hashes, "|")}}
	req, err := q.newReq("POST", q.base+"/api/v2/torrents/recheck", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := q.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 204 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("recheck: %s: %s", resp.Status, bytes.TrimSpace(b))
	}
	return nil
}

func (q *httpQBit) TransferDlSpeed() (int64, error) {
	var out struct {
		DlInfoSpeed int64 `json:"dl_info_speed"`
	}
	if err := q.get("/api/v2/transfer/info", &out); err != nil {
		return 0, err
	}
	return out.DlInfoSpeed, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
