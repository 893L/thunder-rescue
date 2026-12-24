package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Minimal bencode decoder. Strings are returned as []byte to preserve raw bytes.
type bdecoder struct {
	b []byte
	i int
}

func (d *bdecoder) decode() (any, error) {
	if d.i >= len(d.b) {
		return nil, fmt.Errorf("eof")
	}
	switch c := d.b[d.i]; {
	case c == 'i':
		end := bytes.IndexByte(d.b[d.i:], 'e')
		if end < 0 {
			return nil, fmt.Errorf("unterminated int")
		}
		v, err := strconv.ParseInt(string(d.b[d.i+1:d.i+end]), 10, 64)
		d.i += end + 1
		return v, err
	case c == 'l':
		d.i++
		var out []any
		for d.i < len(d.b) && d.b[d.i] != 'e' {
			v, err := d.decode()
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		d.i++
		return out, nil
	case c == 'd':
		d.i++
		out := map[string]any{}
		for d.i < len(d.b) && d.b[d.i] != 'e' {
			k, err := d.decode()
			if err != nil {
				return nil, err
			}
			ks, ok := k.([]byte)
			if !ok {
				return nil, fmt.Errorf("dict key not string")
			}
			v, err := d.decode()
			if err != nil {
				return nil, err
			}
			out[string(ks)] = v
		}
		d.i++
		return out, nil
	default:
		colon := bytes.IndexByte(d.b[d.i:], ':')
		if colon < 0 {
			return nil, fmt.Errorf("bad string")
		}
		n, err := strconv.Atoi(string(d.b[d.i : d.i+colon]))
		if err != nil {
			return nil, err
		}
		start := d.i + colon + 1
		if start+n > len(d.b) {
			return nil, fmt.Errorf("string overrun")
		}
		v := d.b[start : start+n]
		d.i = start + n
		return v, nil
	}
}

func bstr(v any) string {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return ""
}
func bint(v any) int64 {
	if n, ok := v.(int64); ok {
		return n
	}
	return 0
}

type TorrentFileEntry struct {
	Path string // slash-joined path components (without root name for multi-file)
	Size int64
}

type TorrentMeta struct {
	InfoHash    string
	Name        string
	Announce    string
	PieceLength int64
	Pieces      [][]byte           // 20-byte SHA1 each
	Files       []TorrentFileEntry // for multi-file: paths relative to root dir; single-file: [name]
	TotalSize   int64
	Private     bool
}

// ParseTorrent decodes a .torrent and recomputes the infohash from the raw info dict bytes.
func ParseTorrent(raw []byte) (*TorrentMeta, error) {
	// locate raw info dict span for hashing
	infoSpan, err := findInfoSpan(raw)
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum(infoSpan)
	d := &bdecoder{b: raw}
	v, err := d.decode()
	if err != nil {
		return nil, err
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("torrent root not dict")
	}
	info, ok := root["info"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("missing info dict")
	}
	m := &TorrentMeta{InfoHash: hex.EncodeToString(sum[:]), Name: bstr(info["name"]), Announce: bstr(root["announce"])}
	m.PieceLength = bint(info["piece length"])
	if pb, ok := info["pieces"].([]byte); ok && m.PieceLength > 0 {
		for i := 0; i+20 <= len(pb); i += 20 {
			m.Pieces = append(m.Pieces, pb[i:i+20])
		}
	}
	if fv, ok := info["files"].([]any); ok {
		for _, e := range fv {
			fm, _ := e.(map[string]any)
			var parts []string
			if pv, ok := fm["path"].([]any); ok {
				for _, p := range pv {
					parts = append(parts, bstr(p))
				}
			}
			sz := bint(fm["length"])
			m.Files = append(m.Files, TorrentFileEntry{Path: strings.Join(parts, "/"), Size: sz})
			m.TotalSize += sz
		}
	} else {
		sz := bint(info["length"])
		m.Files = append(m.Files, TorrentFileEntry{Path: m.Name, Size: sz})
		m.TotalSize = sz
	}
	if pv, ok := info["private"].(int64); ok && pv == 1 {
		m.Private = true
	}
	return m, nil
}

func findInfoSpan(raw []byte) ([]byte, error) {
	// top-level dict: scan keys until "info", then capture its raw encoded span
	d := &bdecoder{b: raw}
	if len(raw) == 0 || raw[0] != 'd' {
		return nil, fmt.Errorf("not a dict")
	}
	d.i = 1
	for d.i < len(raw) && raw[d.i] != 'e' {
		k, err := d.decode()
		if err != nil {
			return nil, err
		}
		ks := string(k.([]byte))
		start := d.i
		if _, err := d.decode(); err != nil {
			return nil, err
		}
		if ks == "info" {
			return raw[start:d.i], nil
		}
	}
	return nil, fmt.Errorf("info key not found")
}
