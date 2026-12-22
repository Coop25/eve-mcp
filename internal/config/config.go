// Package config reads and validates the server's environment variables.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Version is the released version; release builds set it with -ldflags.
var Version = "0.1.0"

// UserAgent is sent on every outbound request.
func UserAgent() string {
	return "eve-mcp/" + Version + " (+https://github.com/Coop25/eve-mcp)"
}

const (
	defaultPanelAddr  = "127.0.0.1:8090"
	defaultMCPAddr    = "127.0.0.1:8091"
	defaultDataDir    = "/data"
	defaultRefDataURL = "https://data.everef.net/reference-data/reference-data-latest.tar.xz"
)

// Config is the validated configuration.
type Config struct {
	EVEClientID, EVEClientSecret, EVECallbackURL      string
	SecretKey                                         [32]byte
	PanelListenAddr, PanelHost, MCPListenAddr         string
	CFAccessTeamDomain, CFAccessAUD, CFAccessClientID string
	CFAccessPanelAUD, PanelEmail                      string // the panel's Access application and its only user
	DiscordClientID, DiscordClientSecret              string
	DiscordOwnerID                                    string // the only Discord user the panel lets in
	LocalPanelURL                                     string // of the local door; "" = there is none
	PublicMCPURL                                      string // shown on the Connect page only
	AlertDiscordWebhook                               string
	DataDir, RefDataURL                               string
}

// Load reads the configuration through getenv and reports every problem at
// once. Errors name variables but never repeat a secret's value.
func Load(getenv func(string) string) (Config, error) {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	optional := func(name, def string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v
		}
		return def
	}
	required := func(name string) string {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			fail("%s is required", name)
		}
		return v
	}

	c := Config{
		EVEClientID:         required("EVE_CLIENT_ID"),
		EVEClientSecret:     required("EVE_CLIENT_SECRET"),
		EVECallbackURL:      required("EVE_CALLBACK_URL"),
		PanelHost:           required("PANEL_HOST"),
		PanelListenAddr:     optional("PANEL_LISTEN_ADDR", defaultPanelAddr),
		MCPListenAddr:       optional("MCP_LISTEN_ADDR", defaultMCPAddr),
		CFAccessTeamDomain:  required("CF_ACCESS_TEAM_DOMAIN"),
		CFAccessAUD:         required("CF_ACCESS_AUD"),
		CFAccessClientID:    required("CF_ACCESS_CLIENT_ID"),
		CFAccessPanelAUD:    required("CF_ACCESS_PANEL_AUD"),
		PanelEmail:          required("PANEL_EMAIL"),
		DiscordClientID:     required("DISCORD_CLIENT_ID"),
		DiscordClientSecret: required("DISCORD_CLIENT_SECRET"),
		DiscordOwnerID:      required("DISCORD_OWNER_ID"),
		LocalPanelURL:       optional("LOCAL_PANEL_URL", ""),
		PublicMCPURL:        required("PUBLIC_MCP_URL"),
		AlertDiscordWebhook: optional("ALERT_DISCORD_WEBHOOK", ""),
		DataDir:             optional("DATA_DIR", defaultDataDir),
		RefDataURL:          optional("REFDATA_URL", defaultRefDataURL),
	}

	if key := required("EVE_MCP_SECRET_KEY"); key != "" {
		b, err := hex.DecodeString(key)
		if err != nil || len(b) != len(c.SecretKey) {
			fail("EVE_MCP_SECRET_KEY must be 64 hex characters")
		} else {
			copy(c.SecretKey[:], b)
		}
	}

	if c.PanelListenAddr == c.MCPListenAddr && !strings.HasSuffix(c.PanelListenAddr, ":0") {
		fail("PANEL_LISTEN_ADDR and MCP_LISTEN_ADDR must differ")
	}
	if c.CFAccessAUD != "" && c.CFAccessAUD == c.CFAccessPanelAUD {
		fail("CF_ACCESS_AUD and CF_ACCESS_PANEL_AUD must belong to two Access applications")
	}
	if c.PanelEmail != "" && !strings.Contains(c.PanelEmail, "@") {
		fail("PANEL_EMAIL is not an email address")
	}
	if c.DiscordOwnerID != "" {
		if _, err := strconv.ParseUint(c.DiscordOwnerID, 10, 64); err != nil {
			fail("DISCORD_OWNER_ID must be the numeric user ID, not a name")
		}
	}
	if c.LocalPanelURL != "" {
		a, err := netip.ParseAddrPort(c.LocalPanelAddr())
		if err != nil || a.Port() == 0 || !(a.Addr().IsPrivate() || a.Addr().IsLoopback()) || c.LocalPanelURL != "http://"+a.String() {
			fail("LOCAL_PANEL_URL must look like http://192.168.1.10:47615, with this machine's own LAN address")
		}
	}
	if strings.ContainsAny(c.CFAccessTeamDomain, "/:") {
		fail("CF_ACCESS_TEAM_DOMAIN must be a bare hostname such as myteam.cloudflareaccess.com")
	}
	if c.EVECallbackURL != "" {
		if err := checkCallback(c.EVECallbackURL, c.PanelHost); err != nil {
			errs = append(errs, err)
		} else {
			_, c.PanelHost, _ = strings.Cut(c.PanelOrigin(), "://")
		}
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return c, nil
}

// PanelOrigin is the panel's origin, that of EVE_CALLBACK_URL, written as
// browsers do.
func (c Config) PanelOrigin() string {
	u, err := url.Parse(c.EVECallbackURL)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + browserHost(u.Scheme, u.Host)
}

// LocalPanelAddr is the address the local door listens on, "" without one.
func (c Config) LocalPanelAddr() string { return strings.TrimPrefix(c.LocalPanelURL, "http://") }

// browserHost lowers a host's case and drops the scheme's default port.
func browserHost(scheme, host string) string {
	port := ":443"
	if scheme == "http" {
		port = ":80"
	}
	return strings.TrimSuffix(strings.ToLower(host), port)
}

func checkCallback(raw, panelHost string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("EVE_CALLBACK_URL is not a valid URL")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost") {
		return errors.New("EVE_CALLBACK_URL must be https (plain http works only for localhost)")
	}
	if u.Path != "/callback" {
		return errors.New("EVE_CALLBACK_URL must have the path /callback")
	}
	if panelHost != "" && browserHost(u.Scheme, u.Host) != browserHost(u.Scheme, panelHost) {
		return fmt.Errorf("EVE_CALLBACK_URL host %q must equal PANEL_HOST %q", u.Host, panelHost)
	}
	return nil
}
