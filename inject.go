package main

import (
	"bytes"
	"sort"
	"strconv"
)

// InjectTorrentURLs returns torrent bytes with announce/url-list replaced
// (when non-empty), preserving the raw info dict byte-for-byte so the
// infohash is unchanged. Empty tracker/webseed leaves that key untouched.
func InjectTorrentURLs(raw []byte, trackerURL, webSeedBase string) ([]byte, error) {
	if trackerURL == "" && webSeedBase == "" {
		return raw, nil
	}
	infoSpan, err := findInfoSpan(raw)
	if err != nil {
		return nil, err
	}
	d := &bdecoder{b: raw}
	v, err := d.decode()
	if err != nil {
		return nil, err
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, errBadTorrent
	}
	if trackerURL != "" {
		root["announce"] = []byte(trackerURL)
	}
	if webSeedBase != "" {
		meta, err := ParseTorrent(raw)
		if err != nil {
			return nil, err
		}
		root["url-list"] = []byte(webSeedBase + meta.InfoHash + "/")
	}
	keys := make([]string, 0, len(root))
	for k := range root {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteByte('d')
	for _, k := range keys {
		buf.WriteString(strconv.Itoa(len(k)))
		buf.WriteByte(':')
		buf.WriteString(k)
		if k == "info" {
			buf.Write(infoSpan)
		} else {
			encodeBenc(&buf, root[k])
		}
	}
	buf.WriteByte('e')
	return buf.Bytes(), nil
}

var errBadTorrent = &bencErr{"torrent root is not a dict"}

type bencErr struct{ s string }

func (e *bencErr) Error() string { return e.s }

func encodeBenc(buf *bytes.Buffer, v any) {
	switch t := v.(type) {
	case []byte:
		buf.WriteString(strconv.Itoa(len(t)))
		buf.WriteByte(':')
		buf.Write(t)
	case int64:
		buf.WriteByte('i')
		buf.WriteString(strconv.FormatInt(t, 10))
		buf.WriteByte('e')
	case []any:
		buf.WriteByte('l')
		for _, e := range t {
			encodeBenc(buf, e)
		}
		buf.WriteByte('e')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('d')
		for _, k := range keys {
			buf.WriteString(strconv.Itoa(len(k)))
			buf.WriteByte(':')
			buf.WriteString(k)
			encodeBenc(buf, t[k])
		}
		buf.WriteByte('e')
	}
}
