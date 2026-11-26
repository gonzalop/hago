package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type zwaveUISettings struct {
	MQTT    zwaveUIMQTT    `json:"mqtt"`
	Gateway zwaveUIGateway `json:"gateway"`
	Zwave   zwaveUIZwave   `json:"zwave"`
}

type zwaveUIMQTT struct {
	Disabled bool `json:"disabled"`
}

type zwaveUIGateway struct {
	HassDiscovery bool `json:"hassDiscovery"`
}

type zwaveUIZwave struct {
	Enabled                        bool                `json:"enabled"`
	Port                           string              `json:"port"`
	ServerEnabled                  bool                `json:"serverEnabled"`
	ServerPort                     int                 `json:"serverPort"`
	ServerServiceDiscoveryDisabled bool                `json:"serverServiceDiscoveryDisabled"`
	SecurityKeys                   zwaveUISecurityKeys `json:"securityKeys"`
	SecurityKeysLongRange          zwaveUILRKeys       `json:"securityKeysLongRange"`
}

type zwaveUISecurityKeys struct {
	S0Legacy          string `json:"S0_Legacy,omitempty"`
	S2AccessControl   string `json:"S2_AccessControl,omitempty"`
	S2Authenticated   string `json:"S2_Authenticated,omitempty"`
	S2Unauthenticated string `json:"S2_Unauthenticated,omitempty"`
}

type zwaveUILRKeys struct {
	S2AccessControl string `json:"S2_AccessControl,omitempty"`
	S2Authenticated string `json:"S2_Authenticated,omitempty"`
}

func runZwaveSeed(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("zwave-seed", flag.ContinueOnError)
	port := fs.String("port", "/dev/zwave", "serial device path inside zwave-js-ui")
	force := fs.Bool("force", false, "overwrite existing settings.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("usage: hago zwave-seed [-port /dev/zwave] [-force] <config-dir> <zwave-store-dir>")
	}
	return seedZwaveUISettings(fs.Arg(0), fs.Arg(1), *port, *force, out)
}

func seedZwaveUISettings(configDir, storeDir, port string, force bool, out io.Writer) error {
	dst := filepath.Join(storeDir, "settings.json")
	if !force {
		if _, err := os.Stat(dst); err == nil {
			fmt.Fprintf(out, "zwave-seed: %s already exists (use -force to overwrite)\n", dst)
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat %s: %w", dst, err)
		}
	}

	keys, lrKeys, count, err := loadZwaveKeysFromConfig(configDir)
	if err != nil {
		return err
	}

	settings := zwaveUISettings{
		MQTT:    zwaveUIMQTT{Disabled: true},
		Gateway: zwaveUIGateway{HassDiscovery: false},
		Zwave: zwaveUIZwave{
			Enabled:                        true,
			Port:                           port,
			ServerEnabled:                  true,
			ServerPort:                     3000,
			ServerServiceDiscoveryDisabled: true,
			SecurityKeys:                   keys,
			SecurityKeysLongRange:          lrKeys,
		},
	}

	raw, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}
	raw = append(raw, '\n')

	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		return fmt.Errorf("create store dir: %w", err)
	}
	tmp, err := os.CreateTemp(storeDir, "settings.json.tmp.*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("rename %s: %w", dst, err)
	}
	cleanup = false

	if count > 0 {
		fmt.Fprintf(out, "zwave-seed: wrote %s (imported %d security key(s) from core.config_entries)\n", dst, count)
	} else {
		fmt.Fprintf(out, "zwave-seed: wrote %s (no zwave_js security keys found in %s)\n", dst, configDir)
	}
	return nil
}

func loadZwaveKeysFromConfig(configDir string) (zwaveUISecurityKeys, zwaveUILRKeys, int, error) {
	path := filepath.Join(configDir, ".storage", "core.config_entries")
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return zwaveUISecurityKeys{}, zwaveUILRKeys{}, 0, nil
		}
		return zwaveUISecurityKeys{}, zwaveUILRKeys{}, 0, fmt.Errorf("read %s: %w", path, err)
	}

	var doc struct {
		Data struct {
			Entries []struct {
				Domain string         `json:"domain"`
				Data   map[string]any `json:"data"`
			} `json:"entries"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return zwaveUISecurityKeys{}, zwaveUILRKeys{}, 0, fmt.Errorf("parse %s: %w", path, err)
	}

	var keys zwaveUISecurityKeys
	var lr zwaveUILRKeys
	for _, entry := range doc.Data.Entries {
		if entry.Domain != "zwave_js" {
			continue
		}
		s0 := normalizeHexKey(stringField(entry.Data, "s0_legacy_key"))
		if s0 == "" {
			s0 = normalizeHexKey(stringField(entry.Data, "network_key"))
		}
		keys = zwaveUISecurityKeys{
			S0Legacy:          s0,
			S2AccessControl:   normalizeHexKey(stringField(entry.Data, "s2_access_control_key")),
			S2Authenticated:   normalizeHexKey(stringField(entry.Data, "s2_authenticated_key")),
			S2Unauthenticated: normalizeHexKey(stringField(entry.Data, "s2_unauthenticated_key")),
		}
		lr = zwaveUILRKeys{
			S2AccessControl: normalizeHexKey(stringField(entry.Data, "lr_s2_access_control_key")),
			S2Authenticated: normalizeHexKey(stringField(entry.Data, "lr_s2_authenticated_key")),
		}
		break
	}

	count := 0
	for _, k := range []string{
		keys.S0Legacy, keys.S2AccessControl, keys.S2Authenticated, keys.S2Unauthenticated,
		lr.S2AccessControl, lr.S2Authenticated,
	} {
		if k != "" {
			count++
		}
	}
	return keys, lr, count, nil
}

func stringField(m map[string]any, key string) string {
	v, ok := m[key].(string)
	if !ok {
		return ""
	}
	return v
}

// normalizeHexKey trims whitespace and converts legacy HA "0x01, 0x02, ..."
// network_key notation into plain 32-char hex.
func normalizeHexKey(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if strings.Contains(s, ",") || strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		r := strings.NewReplacer("0x", "", "0X", "", ",", "", " ", "", "\t", "")
		return r.Replace(s)
	}
	return s
}
