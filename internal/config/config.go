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
var Version = "0.2.7"

// Commit and BuiltAt say what a release build was made of; "" in other builds.
var Commit, BuiltAt string

// UserAgent is sent on every outbound request.
func UserAgent() string {
	return "eve-mcp/" + Version + " (+https://github.com/Coop25/eve-mcp)"
}

const (
	defaultPanelAddr  = "127.0.0.1:8090"
	defaultMCPAddr    = "127.0.0.1:8091"
	defaultDataDir    = "/data"
	defaultRefDataURL = "https://data.everef.net/reference-data/reference-data-latest.tar.xz"
	defaultScoutURL   = "https://api.eve-scout.com/v2/public/signatures"
	defaultDogmaURL   = "https://registry.npmjs.org/@eveshipfit/sde/latest"
)

// Config is the validated configuration.
type Config struct {
	EVEClientID, EVEClientSecret, EVECallbackURL string
	SecretKey                                    [32]byte
	PanelListenAddr, PanelHost, MCPListenAddr    string
	DiscordClientID, DiscordClientSecret         string
	DiscordOwnerID                               string // the admin
	LocalPanelURL                                string // of the local door; "" = there is none
	PublicMCPURL                                 string // where clients reach /mcp
	AlertDiscordWebhook                          string
	DataDir, RefDataURL, DogmaDataURL            string
	ThreatServerURL, ThreatServerToken           string // of an EVE Threat Server; "" = there is none
	EVEScoutURL                                  string // "" = switched off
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
		DiscordClientID:     required("DISCORD_CLIENT_ID"),
		DiscordClientSecret: required("DISCORD_CLIENT_SECRET"),
		DiscordOwnerID:      required("DISCORD_OWNER_ID"),
		LocalPanelURL:       optional("LOCAL_PANEL_URL", ""),
		PublicMCPURL:        required("PUBLIC_MCP_URL"),
		AlertDiscordWebhook: optional("ALERT_DISCORD_WEBHOOK", ""),
		DataDir:             optional("DATA_DIR", defaultDataDir),
		RefDataURL:          optional("REFDATA_URL", defaultRefDataURL),
		DogmaDataURL:        optional("DOGMA_DATA_URL", defaultDogmaURL),
		ThreatServerURL:     optional("THREAT_SERVER_URL", ""),
		ThreatServerToken:   optional("THREAT_SERVER_TOKEN", ""),
		EVEScoutURL:         optional("EVE_SCOUT_URL", defaultScoutURL),
	}
	if strings.EqualFold(c.EVEScoutURL, "off") {
		c.EVEScoutURL = ""
	}
	if c.EVEScoutURL != "" && !safeURL(c.EVEScoutURL) {
		fail("EVE_SCOUT_URL must be an https URL, or off")
	}
	if (c.ThreatServerURL == "") != (c.ThreatServerToken == "") {
		fail("THREAT_SERVER_URL and THREAT_SERVER_TOKEN go together: set both or neither")
	} else if c.ThreatServerURL != "" {
		if u, err := threatURL(c.ThreatServerURL); err != nil {
			errs = append(errs, err)
		} else {
			c.ThreatServerURL = u
		}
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
	if c.PublicMCPURL != "" {
		if err := checkMCP(c.PublicMCPURL, c.PanelHost); err != nil {
			errs = append(errs, err)
		}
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

const activityPath = "/api/v1/systems/activity"

// threatURL is the address of the kill activity API. The server's own address
// is enough; so is the full one, as its Profile page shows it.
func threatURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || !safeURL(raw) || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("THREAT_SERVER_URL must be an https URL; plain http works only for a name without dots, such as a container's, and for private addresses")
	}
	if strings.Trim(u.Path, "/") == "" {
		u.Path = activityPath
	}
	return u.String(), nil
}

// safeURL is whether a token may be sent there: with TLS, or inside this
// machine or network.
func safeURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	if u.Scheme != "http" {
		return u.Scheme == "https"
	}
	host := u.Hostname()
	if a, err := netip.ParseAddr(host); err == nil {
		return a.IsLoopback() || a.IsPrivate()
	}
	return !strings.Contains(host, ".") // localhost, or a container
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

// checkMCP checks the address clients are given. They compare it letter by
// letter, so it must be written as they write it.
func checkMCP(raw, panelHost string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || raw != u.Scheme+"://"+browserHost(u.Scheme, u.Host)+"/mcp" {
		return errors.New("PUBLIC_MCP_URL must look like https://eve-mcp.example.com/mcp, in lower case")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost") {
		return errors.New("PUBLIC_MCP_URL must be https (plain http works only for localhost)")
	}
	if u.Host == browserHost(u.Scheme, panelHost) {
		return errors.New("PUBLIC_MCP_URL must have another host than PANEL_HOST")
	}
	return nil
}
