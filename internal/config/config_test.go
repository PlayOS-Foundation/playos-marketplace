// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"crypto/ed25519"
	"encoding/hex"
	"strings"
	"testing"
)

func TestLoadDefaultsAndOverrides(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL":                 "postgres://u:p@db:5432/playos_marketplace?sslmode=disable",
		"PLAYOS_MARKETPLACE_STORE_KEY": "2122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f40",
	}
	cfg, err := LoadFrom(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":8080" || cfg.DataDir != "/srv/marketplace" ||
		cfg.PublicBaseURL != "http://localhost:8080" || cfg.StoreID != "official" ||
		cfg.StoreName != "PlayOS Store" || cfg.MaxUploadBytes != 1024*1024*1024 ||
		cfg.MaxAPIVersion != 1 || len(cfg.AllowedPublicKeys) != 1 ||
		len(cfg.Clients) != 3 || len(cfg.Architectures) != 1 || cfg.Architectures[0] != "x86_64" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.StoreKeyFingerprint == "" || len(cfg.StorePublicKey) != ed25519.PublicKeySize {
		t.Fatalf("store key not derived: %+v", cfg)
	}
	hexPub := hex.EncodeToString(cfg.StorePublicKey)
	if hexPub != "e7f162a10bec559afea195e4dce84b69568d5d2cb0963eb446c0685e2b17f2f0" {
		t.Fatalf("store pub mismatch: %s", hexPub)
	}

	env["PLAYOS_MARKETPLACE_PUBLIC_BASE_URL"] = "https://store.playos.dev/"
	env["PLAYOS_MARKETPLACE_STORE_ID"] = "official"
	env["PLAYOS_MARKETPLACE_STORE_NAME"] = "PlayOS Store"
	env["PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS"] = "79b5562e8fe654f94078b112e8a98ba7901f853ae695bed7e0e3910bad049664,5/FioQvsVZr+oZXk3OhLaVaNXSywlj60RsBoXisX8vA="
	env["PLAYOS_MARKETPLACE_CLIENTS"] = "playos-publisher"
	env["PLAYOS_MARKETPLACE_MAX_UPLOAD_BYTES"] = "1024"
	env["PLAYOS_MARKETPLACE_MAX_API_VERSION"] = "2"
	env["PLAYOS_MARKETPLACE_ARCHITECTURES"] = "x86_64,aarch64"
	env["PLAYOS_MARKETPLACE_PORTAL_EXTRA_CONNECT_SRC"] = "https://auth.lvh.me:18443, http://localhost:*"
	env["PLAYOS_MARKETPLACE_STORE_DESCRIPTION"] = "Community games"
	env["PLAYOS_MARKETPLACE_STORE_HOMEPAGE"] = "https://store.playos.dev/"
	env["PLAYOS_MARKETPLACE_STORE_ACCENT"] = "#22ccff"
	env["PLAYOS_MARKETPLACE_STORE_LOGO_URL"] = "https://store.playos.dev/assets/logo.svg"
	cfg, err = LoadFrom(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicBaseURL != "https://store.playos.dev" || len(cfg.AllowedPublicKeys) != 2 ||
		cfg.MaxUploadBytes != 1024 || cfg.MaxAPIVersion != 2 || len(cfg.Architectures) != 2 {
		t.Fatalf("unexpected overrides: %+v", cfg)
	}
	if len(cfg.PortalExtraConnectSrc) != 2 || cfg.PortalExtraConnectSrc[0] != "https://auth.lvh.me:18443" ||
		cfg.PortalExtraConnectSrc[1] != "http://localhost:*" {
		t.Fatalf("unexpected extra connect-src: %v", cfg.PortalExtraConnectSrc)
	}
	if cfg.StoreDescription != "Community games" || cfg.StoreHomepage != "https://store.playos.dev/" ||
		cfg.StoreAccent != "#22ccff" || cfg.StoreLogoURL != "https://store.playos.dev/assets/logo.svg" {
		t.Fatalf("unexpected store presentation: %+v", cfg)
	}
	env["PLAYOS_MARKETPLACE_STORE_LOGO_URL"] = "/assets/logo.svg"
	if cfg, err = LoadFrom(func(k string) string { return env[k] }); err != nil || cfg.StoreLogoURL != "/assets/logo.svg" {
		t.Fatalf("same-origin logo path rejected: %v %+v", err, cfg)
	}
}

func TestLoadRejectsInvalid(t *testing.T) {
	key := "2122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f40"
	base := func() map[string]string {
		return map[string]string{
			"DATABASE_URL":                 "postgres://u:p@db/db",
			"PLAYOS_MARKETPLACE_STORE_KEY": key,
		}
	}
	cases := []func(map[string]string){
		func(e map[string]string) { delete(e, "DATABASE_URL") },
		func(e map[string]string) { delete(e, "PLAYOS_MARKETPLACE_STORE_KEY") },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_KEY"] = "not-a-key" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_PUBLIC_BASE_URL"] = "ftp://x" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_ID"] = "../bad" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS"] = "zz" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_MAX_UPLOAD_BYTES"] = "0" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_MAX_API_VERSION"] = "0" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_CLIENTS"] = "," },
		func(e map[string]string) {
			e["PLAYOS_MARKETPLACE_PORTAL_EXTRA_CONNECT_SRC"] = "https://evil.test;script-src *"
		},
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_PORTAL_EXTRA_CONNECT_SRC"] = "*" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_PORTAL_EXTRA_CONNECT_SRC"] = "https://x/path" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_ACCENT"] = "blue" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_ACCENT"] = "#12345" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_HOMEPAGE"] = "http://store.playos.dev/" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_LOGO_URL"] = "https://evil.example/logo.png" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_LOGO_URL"] = "/../secret.svg" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_LOGO_URL"] = "javascript:alert(1)" },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_DESCRIPTION"] = strings.Repeat("x", 301) },
		func(e map[string]string) { e["PLAYOS_MARKETPLACE_STORE_DESCRIPTION"] = "bad\x01text" },
	}
	for i, mutate := range cases {
		env := base()
		mutate(env)
		if _, err := LoadFrom(func(k string) string { return env[k] }); err == nil {
			t.Fatalf("case %d: invalid config accepted", i)
		}
	}
}

func TestLoadPreLaunch(t *testing.T) {
	base := func() map[string]string {
		return map[string]string{
			"DATABASE_URL":                 "postgres://u:p@db/db",
			"PLAYOS_MARKETPLACE_STORE_KEY": "2122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f40",
		}
	}
	env := base()
	env["PLAYOS_MARKETPLACE_PRELAUNCH"] = "1"
	if _, err := LoadFrom(func(k string) string { return env[k] }); err == nil {
		t.Fatal("prelaunch without auth session url accepted")
	}
	env["PLAYOS_MARKETPLACE_AUTH_SESSION_URL"] = "ftp://bad/session"
	if _, err := LoadFrom(func(k string) string { return env[k] }); err == nil {
		t.Fatal("prelaunch with invalid auth session url accepted")
	}
	env["PLAYOS_MARKETPLACE_AUTH_SESSION_URL"] = "http://web:8080/auth/session/"
	cfg, err := LoadFrom(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.PreLaunch || cfg.AuthSessionURL != "http://web:8080/auth/session" {
		t.Fatalf("prelaunch cfg = %+v", cfg)
	}
	env = base()
	cfg, err = LoadFrom(func(k string) string { return env[k] })
	if err != nil || cfg.PreLaunch || cfg.AuthSessionURL != "" {
		t.Fatalf("prelaunch default = %+v %v", cfg, err)
	}
}
