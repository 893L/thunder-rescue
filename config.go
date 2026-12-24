package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Config mirrors the Windows user's machine layout. No VNT, no SSH:
// Thunder DB and save dir are local, NAS is reached via SMB share + qBit WebUI.
type Config struct {
	ThunderDBPath   string `json:"thunder_db_path"`
	ThunderExePath  string `json:"thunder_exe_path"`
	TorrentsDir     string `json:"torrents_dir"` // profiles\Torrents (seed copies for db-import)
	ThunderSavePath string `json:"thunder_save_path"`
	NASShare        string `json:"nas_share"` // SMB path to qBit save root, e.g. \\NAS\annas-archive-seed
	QBitURL         string `json:"qbit_url"`
	QBitUser        string `json:"qbit_user,omitempty"`
	QBitPass        string `json:"qbit_pass,omitempty"`

	StateFile string `json:"state_file,omitempty"`

	SyncIntervalMin     int `json:"sync_interval_min"`
	PatrolIntervalMin   int `json:"patrol_interval_min"`
	OrganizeIntervalMin int `json:"organize_interval_min"`

	PatrolGraceMin      int     `json:"patrol_grace_min"`
	PatrolTargetActive  int     `json:"patrol_target_active"`
	PatrolMaxKick       int     `json:"patrol_max_kick"`
	PatrolMaxReplace    int     `json:"patrol_max_replace_tasks"`
	PatrolMaxReplaceGiB float64 `json:"patrol_max_replace_gib"`
	MinEFreeGiB         float64 `json:"min_e_free_gib"`
	MaxTorrentGiB       float64 `json:"max_torrent_gib"`

	ImportMode  string `json:"import_mode"`            // "ui" (ShellExecute+click) | "none"
	TrackerURL  string `json:"tracker_url,omitempty"`  // optional, overrides torrent announce in BtTask
	WebSeedBase string `json:"webseed_base,omitempty"` // optional BEP19 base, e.g. https://nas:19001/

	OrganizeMinProg     float64 `json:"organize_min_prog"`
	OrganizeMaxProg     float64 `json:"organize_max_prog"`
	OrganizeMaxPieces   int     `json:"organize_max_missing_pieces"`
	RecheckQuietSec     int     `json:"recheck_quiet_sec"`
	RecheckGapSec       int     `json:"recheck_gap_sec"`
	RecheckMaxPerRun    int     `json:"recheck_max_per_run"`
	MaxDownloadSpeedMiB float64 `json:"recheck_max_dl_mib"`
}

func defaultConfig() *Config {
	return &Config{
		ThunderDBPath:   `D:\Program Files\Thunder Network\Thunder\profiles\TaskDb.dat`,
		ThunderExePath:  `D:\Program Files\Thunder Network\Thunder\program\Thunder.exe`,
		TorrentsDir:     `D:\Program Files\Thunder Network\Thunder\profiles\Torrents`,
		ThunderSavePath: `E:\迅雷下载`,
		NASShare:        `\\NAS\annas-archive-seed`,
		QBitURL:         `http://127.0.0.1:8080`,
		SyncIntervalMin: 2, PatrolIntervalMin: 30, OrganizeIntervalMin: 60,
		PatrolGraceMin: 30, PatrolTargetActive: 25, PatrolMaxKick: 60,
		PatrolMaxReplace: 30, PatrolMaxReplaceGiB: 80, MinEFreeGiB: 180,
		MaxTorrentGiB:   10,
		ImportMode:      "ui",
		OrganizeMinProg: 0.5, OrganizeMaxProg: 1.0, OrganizeMaxPieces: 2000,
		RecheckQuietSec: 1200, RecheckGapSec: 300, RecheckMaxPerRun: 3,
		MaxDownloadSpeedMiB: 1.0,
	}
}

func loadConfig(path string) (*Config, error) {
	cfg := defaultConfig()
	if path == "" {
		exe, err := os.Executable()
		if err == nil {
			path = filepath.Join(filepath.Dir(exe), "thunder-rescue.json")
		} else {
			path = "thunder-rescue.json"
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			if cfg.StateFile == "" {
				cfg.StateFile = "thunder_rescue_state.json"
			}
			return cfg, nil
		}
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if cfg.StateFile == "" {
		cfg.StateFile = filepath.Join(filepath.Dir(path), "thunder_rescue_state.json")
	}
	return cfg, nil
}
