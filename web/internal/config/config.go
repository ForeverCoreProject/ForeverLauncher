// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package config is the website's settings, from the same environment variables and with the same defaults as the
// Python website's.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/store"
)

// Config is the website's settings.
type Config struct {
	NewsDir            string
	LauncherTag        string
	SOAPUser           string
	SOAPPassword       string
	WorldHost          string
	ServerName         string
	GameVersion        string
	PublicAddress      string
	CACert             string
	LauncherLinuxURL   string
	LauncherWindowsURL string
	LauncherMacURL     string
	DownloadsDir       string
	AddonsDir          string
	SOAPURL            string
	CommunityCache     string
	Addr               string
	WowUpCache         string
	AddonsIndexURL     string
	AddonsIndexCache   string
	LauncherRepo       string
	GamesFile          string
	GitHubToken        string
	PatchNotesRepo     string
	ClientIPHeader     string
	ClientIPSecret     string
	StaticDir          string
	// The players' Copy character page (/characters): the live realms copied from and the test realms copied to,
	// each "name,soap URL,characters database" entries separated by ";"; off while either is empty or "none". BNetRESTURL is bnetserver's
	// login REST, where players sign in.
	CopyFrom    string
	CopyTo      string
	BNetRESTURL string
	// The admin API's (web/app/admin.py, settings.py), read once at start as Python read them at import.
	BNetHost                string
	WorldWorkload           string
	RealmEnvConfigMap       string
	RealmOverridesConfigMap string
	DB                      store.Config
	WorldPort               int
	RatePerHour             int
	BNetPort                int
	AuthFailuresPerHour     int
	WowUpOn                 bool
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

// pyInt is Python's int(text): surrounding whitespace, a sign, and _ between digits.
func pyInt(key, def string) (int, error) {
	text := env(key, def)
	s := py.Strip(text)
	if strings.HasPrefix(s, "_") || strings.HasSuffix(s, "_") || strings.Contains(s, "__") {
		return 0, fmt.Errorf("%s: invalid literal for int(): %q", key, text)
	}
	n, err := strconv.Atoi(strings.ReplaceAll(s, "_", ""))
	if err != nil {
		return 0, fmt.Errorf("%s: invalid literal for int(): %q", key, text)
	}
	return n, nil
}

// Load reads the environment. DB_PASSWORD and SOAP_PASSWORD are required, as they were.
func Load() (*Config, error) {
	c := &Config{
		DB: store.Config{
			Host: env("DB_HOST", "mysql"),
			User: env("DB_USER", "trinity"),
		},
		SOAPURL:                 env("SOAP_URL", "http://worldserver:7878/"),
		SOAPUser:                strings.ToUpper(env("SOAP_USER", "FOREVERWEB")),
		WorldHost:               env("WORLD_HOST", "worldserver"),
		ServerName:              env("SERVER_NAME", "Forever"),
		GameVersion:             env("GAME_VERSION", "1.60.1"),
		PublicAddress:           env("PUBLIC_ADDRESS", ""),
		CACert:                  env("CA_CERT", "/certs/ca/forever_root_ca.crt"),
		LauncherLinuxURL:        env("LAUNCHER_LINUX_URL", ""),
		LauncherWindowsURL:      env("LAUNCHER_WINDOWS_URL", ""),
		LauncherMacURL:          env("LAUNCHER_MAC_URL", ""),
		DownloadsDir:            env("DOWNLOADS_DIR", "/downloads"),
		AddonsDir:               env("ADDONS_DIR", "/addons"),
		NewsDir:                 env("NEWS_DIR", "/news"),
		GamesFile:               env("GAMES_FILE", "/games/games.json"),
		CommunityCache:          env("COMMUNITY_CACHE", "/tmp/forever-community.json"),
		WowUpCache:              env("WOWUP_CACHE", "/tmp/forever-wowup.json"),
		WowUpOn:                 env("WOWUP_HUB", "1") != "0",
		AddonsIndexURL:          py.Strip(env("ADDONS_INDEX_URL", "")),
		AddonsIndexCache:        env("ADDONS_INDEX_CACHE", "/tmp/forever-addons-index.json"),
		LauncherRepo:            env("LAUNCHER_REPO", ""),
		LauncherTag:             py.Strip(env("LAUNCHER_TAG", "")),
		GitHubToken:             env("GITHUB_TOKEN", ""),
		PatchNotesRepo:          env("PATCH_NOTES_REPO", ""),
		ClientIPHeader:          strings.ToLower(py.Strip(env("CLIENT_IP_HEADER", ""))),
		ClientIPSecret:          py.Strip(env("CLIENT_IP_SECRET", "")),
		StaticDir:               "static",
		CopyFrom:                py.Strip(env("CHARACTER_COPY_FROM", "")),
		CopyTo:                  py.Strip(env("CHARACTER_COPY_TO", "")),
		BNetRESTURL:             strings.TrimRight(env("BNET_REST_URL", "https://bnetserver:8081/bnetserver"), "/"),
		Addr:                    ":8000",
		BNetHost:                env("BNET_HOST", "bnetserver"),
		WorldWorkload:           or(env("WORLD_WORKLOAD", ""), "worldserver"),
		RealmEnvConfigMap:       or(env("REALM_ENV_CONFIGMAP", ""), "forever-env"),
		RealmOverridesConfigMap: or(env("REALM_OVERRIDES_CONFIGMAP", ""), "overrides"),
	}
	var ok bool
	if c.DB.Password, ok = os.LookupEnv("DB_PASSWORD"); !ok {
		return nil, fmt.Errorf("DB_PASSWORD is required")
	}
	if c.SOAPPassword, ok = os.LookupEnv("SOAP_PASSWORD"); !ok {
		return nil, fmt.Errorf("SOAP_PASSWORD is required")
	}
	var err error
	if c.DB.Port, err = pyInt("DB_PORT", "3306"); err != nil {
		return nil, err
	}
	if c.WorldPort, err = pyInt("WORLD_PORT", "8085"); err != nil {
		return nil, err
	}
	if c.RatePerHour, err = pyInt("SIGNUPS_PER_IP_PER_HOUR", "3"); err != nil {
		return nil, err
	}
	if c.AuthFailuresPerHour, err = pyInt("ADMIN_AUTH_FAILURES_PER_IP_PER_HOUR", "10"); err != nil {
		return nil, err
	}
	if c.BNetPort, err = pyInt("BNET_PORT", "1119"); err != nil {
		return nil, err
	}
	return c, nil
}

// or is Python's `a or b` of two strings.
func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
