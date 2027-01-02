// SPDX-License-Identifier: AGPL-3.0-only

// Package config loads and validates marketplaced configuration.
package config

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/PlayOS-Foundation/playos-marketplace/internal/keys"
)

const DefaultAllowedPubKey = "ac908bc7d69f3a582c2f62c54b231a9ff2b9814983af3355cffc11473e0cc05d"

var storeIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// portalConnectSrcRe matches one CSP connect-src source expression accepted for the
// portal pages: 'self' or an http(s) origin (a wildcard port is allowed for local dev).
var portalConnectSrcRe = regexp.MustCompile(`^(https?://[A-Za-z0-9.\-]+(:[0-9]+|:\*)?|'self')$`)

// Config is the service configuration.
type Config struct {
	DatabaseURL         string
	HTTPAddr            string
	DataDir             string
	PublicBaseURL       string
	StoreID             string
	StoreName           string
	StoreDescription    string
	StoreHomepage       string
	StoreAccent         string
	StoreLogoURL        string
	StoreKey            ed25519.PrivateKey
	StorePublicKey      ed25519.PublicKey
	StoreKeyFingerprint string
	AllowedPublicKeys   []ed25519.PublicKey
	Issuer              string
	JWKSURL             string
	Clients             []string
	MaxUploadBytes      int64
	MaxMediaBytes       int64
	MaxAPIVersion       int
	Architectures       []string
	DeltaMaxBases       int
	// PortalExtraConnectSrc lists additional connect-src sources injected into the
	// portal Content-Security-Policy meta tag (local/LAN stacks only; empty in production).
	PortalExtraConnectSrc []string
	// PreLaunch closes the public storefront until launch (Sprint 176): portal
	// pages and public catalog/download endpoints require an authorized signed-in
	// session (verified via AuthSessionURL against the PlayOSUniverse BFF); the
	// device store worker and the site snapshot generator stay allowlisted by
	// User-Agent.
	PreLaunch      bool
	AuthSessionURL string
}

// Load reads configuration from the process environment.
func Load() (Config, error) { return LoadFrom(os.Getenv) }

// LoadFrom reads configuration from getenv (used by tests).
func LoadFrom(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	cfg := Config{
		DatabaseURL:           get("DATABASE_URL", ""),
		HTTPAddr:              get("PLAYOS_HTTP_ADDR", ":8080"),
		DataDir:               get("PLAYOS_MARKETPLACE_DATA_DIR", "/srv/marketplace"),
		PublicBaseURL:         strings.TrimRight(get("PLAYOS_MARKETPLACE_PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		StoreID:               get("PLAYOS_MARKETPLACE_STORE_ID", "official"),
		StoreName:             get("PLAYOS_MARKETPLACE_STORE_NAME", "PlayOS Store"),
		StoreDescription:      get("PLAYOS_MARKETPLACE_STORE_DESCRIPTION", ""),
		StoreHomepage:         get("PLAYOS_MARKETPLACE_STORE_HOMEPAGE", ""),
		StoreAccent:           get("PLAYOS_MARKETPLACE_STORE_ACCENT", ""),
		StoreLogoURL:          get("PLAYOS_MARKETPLACE_STORE_LOGO_URL", ""),
		Issuer:                strings.TrimRight(get("PLAYOS_MARKETPLACE_ISSUER", "https://auth.playos.dev/realms/playos"), "/"),
		JWKSURL:               get("PLAYOS_MARKETPLACE_JWKS_URL", "http://keycloak:8080/realms/playos/protocol/openid-connect/certs"),
		Clients:               splitCSV(get("PLAYOS_MARKETPLACE_CLIENTS", "playos-web,playos-publisher,playos-cli")),
		MaxAPIVersion:         1,
		Architectures:         splitCSV(get("PLAYOS_MARKETPLACE_ARCHITECTURES", "x86_64")),
		PortalExtraConnectSrc: splitCSV(get("PLAYOS_MARKETPLACE_PORTAL_EXTRA_CONNECT_SRC", "")),
		PreLaunch:             parseBool(getenv("PLAYOS_MARKETPLACE_PRELAUNCH")),
		AuthSessionURL:        strings.TrimRight(get("PLAYOS_MARKETPLACE_AUTH_SESSION_URL", ""), "/"),
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}
	if err := validateURL(cfg.PublicBaseURL, "PLAYOS_MARKETPLACE_PUBLIC_BASE_URL"); err != nil {
		return Config{}, err
	}
	if err := validateURL(cfg.Issuer, "PLAYOS_MARKETPLACE_ISSUER"); err != nil {
		return Config{}, err
	}
	if err := validateURL(cfg.JWKSURL, "PLAYOS_MARKETPLACE_JWKS_URL"); err != nil {
		return Config{}, err
	}
	if !storeIDRe.MatchString(cfg.StoreID) || strings.Contains(cfg.StoreID, "..") {
		return Config{}, fmt.Errorf("invalid PLAYOS_MARKETPLACE_STORE_ID %q", cfg.StoreID)
	}
	if err := validateStorePresentation(&cfg); err != nil {
		return Config{}, err
	}
	if len(cfg.Clients) == 0 {
		return Config{}, errors.New("PLAYOS_MARKETPLACE_CLIENTS must list at least one client")
	}

	rawKey := strings.TrimSpace(getenv("PLAYOS_MARKETPLACE_STORE_KEY"))
	keyFile := strings.TrimSpace(getenv("PLAYOS_MARKETPLACE_STORE_KEY_FILE"))
	var priv ed25519.PrivateKey
	var err error
	switch {
	case keyFile != "":
		priv, err = keys.LoadSeedFile(keyFile)
	case rawKey != "":
		priv, err = keys.ParseSeed([]byte(rawKey))
	default:
		return Config{}, errors.New("PLAYOS_MARKETPLACE_STORE_KEY or PLAYOS_MARKETPLACE_STORE_KEY_FILE is required")
	}
	if err != nil {
		return Config{}, fmt.Errorf("store key: %w", err)
	}
	cfg.StoreKey = priv
	cfg.StorePublicKey = priv.Public().(ed25519.PublicKey)
	cfg.StoreKeyFingerprint = keys.Fingerprint(cfg.StorePublicKey)

	allowed := strings.TrimSpace(getenv("PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS"))
	if allowed == "" {
		allowed = DefaultAllowedPubKey
	}
	cfg.AllowedPublicKeys, err = keys.ParsePublicKeyList(allowed)
	if err != nil {
		return Config{}, fmt.Errorf("PLAYOS_MARKETPLACE_ALLOWED_PUBKEYS: %w", err)
	}

	if v := strings.TrimSpace(getenv("PLAYOS_MARKETPLACE_MAX_UPLOAD_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 || n > 8*1024*1024*1024 {
			return Config{}, fmt.Errorf("invalid PLAYOS_MARKETPLACE_MAX_UPLOAD_BYTES %q", v)
		}
		cfg.MaxUploadBytes = n
	} else {
		cfg.MaxUploadBytes = 1024 * 1024 * 1024
	}
	if v := strings.TrimSpace(getenv("PLAYOS_MARKETPLACE_MAX_MEDIA_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 64*1024 || n > 10*1024*1024 {
			return Config{}, fmt.Errorf("invalid PLAYOS_MARKETPLACE_MAX_MEDIA_BYTES %q", v)
		}
		cfg.MaxMediaBytes = n
	} else {
		cfg.MaxMediaBytes = 5 * 1024 * 1024
	}
	if v := strings.TrimSpace(getenv("PLAYOS_MARKETPLACE_MAX_API_VERSION")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return Config{}, fmt.Errorf("invalid PLAYOS_MARKETPLACE_MAX_API_VERSION %q", v)
		}
		cfg.MaxAPIVersion = n
	}
	if v := strings.TrimSpace(getenv("PLAYOS_MARKETPLACE_DELTA_MAX_BASES")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 50 {
			return Config{}, fmt.Errorf("invalid PLAYOS_MARKETPLACE_DELTA_MAX_BASES %q", v)
		}
		cfg.DeltaMaxBases = n
	} else {
		cfg.DeltaMaxBases = 3
	}
	if len(cfg.Architectures) == 0 {
		return Config{}, errors.New("PLAYOS_MARKETPLACE_ARCHITECTURES must list at least one architecture")
	}
	for _, src := range cfg.PortalExtraConnectSrc {
		if !portalConnectSrcRe.MatchString(src) {
			return Config{}, fmt.Errorf("invalid PLAYOS_MARKETPLACE_PORTAL_EXTRA_CONNECT_SRC entry %q", src)
		}
	}
	if cfg.AuthSessionURL != "" {
		if err := validateURL(cfg.AuthSessionURL, "PLAYOS_MARKETPLACE_AUTH_SESSION_URL"); err != nil {
			return Config{}, err
		}
	}
	if cfg.PreLaunch && cfg.AuthSessionURL == "" {
		return Config{}, errors.New("PLAYOS_MARKETPLACE_AUTH_SESSION_URL is required when PLAYOS_MARKETPLACE_PRELAUNCH is enabled")
	}
	return cfg, nil
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

var (
	storeAccentRe   = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	storeLogoSiteRe = regexp.MustCompile(`^/[A-Za-z0-9][A-Za-z0-9._/-]*$`)
)

// validateStorePresentation checks the optional storefront presentation fields
// (Sprint 149): accent is a hex colour, homepage an https URL, and the logo may
// be a same-origin path or an https URL on the store's own public host.
func validateStorePresentation(cfg *Config) error {
	if cfg.StoreDescription != "" {
		if len(cfg.StoreDescription) > 300 {
			return fmt.Errorf("PLAYOS_MARKETPLACE_STORE_DESCRIPTION is too long")
		}
		for _, r := range cfg.StoreDescription {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("invalid PLAYOS_MARKETPLACE_STORE_DESCRIPTION")
			}
		}
	}
	if cfg.StoreHomepage != "" {
		if err := validateURL(cfg.StoreHomepage, "PLAYOS_MARKETPLACE_STORE_HOMEPAGE"); err != nil {
			return err
		}
		u, err := url.Parse(cfg.StoreHomepage)
		if err != nil || u.Scheme != "https" || u.User != nil {
			return fmt.Errorf("PLAYOS_MARKETPLACE_STORE_HOMEPAGE must be an https URL")
		}
	}
	if cfg.StoreAccent != "" && !storeAccentRe.MatchString(cfg.StoreAccent) {
		return fmt.Errorf("PLAYOS_MARKETPLACE_STORE_ACCENT must be a #rrggbb colour")
	}
	if cfg.StoreLogoURL != "" {
		if strings.HasPrefix(cfg.StoreLogoURL, "/") {
			if strings.Contains(cfg.StoreLogoURL, "..") || !storeLogoSiteRe.MatchString(cfg.StoreLogoURL) {
				return fmt.Errorf("invalid PLAYOS_MARKETPLACE_STORE_LOGO_URL %q", cfg.StoreLogoURL)
			}
		} else {
			if err := validateURL(cfg.StoreLogoURL, "PLAYOS_MARKETPLACE_STORE_LOGO_URL"); err != nil {
				return err
			}
			u, err := url.Parse(cfg.StoreLogoURL)
			base, berr := url.Parse(cfg.PublicBaseURL)
			if err != nil || berr != nil || u.Scheme != "https" || u.User != nil || u.Host != base.Host {
				return fmt.Errorf("PLAYOS_MARKETPLACE_STORE_LOGO_URL must be a same-origin path or an https URL on %s", base.Host)
			}
		}
	}
	return nil
}

func splitCSV(v string) []string {
	out := make([]string, 0)
	for _, part := range strings.Split(v, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func validateURL(raw, key string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("%s must be an http(s) URL", key)
	}
	return nil
}
