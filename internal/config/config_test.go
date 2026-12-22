package config

import (
	"strings"
	"testing"
)

func validEnv() map[string]string {
	return map[string]string{
		"EVE_CLIENT_ID":         "cid",
		"EVE_CLIENT_SECRET":     "csecret",
		"EVE_CALLBACK_URL":      "https://eve.example.com/callback",
		"EVE_MCP_SECRET_KEY":    strings.Repeat("0a", 32),
		"PANEL_HOST":            "eve.example.com",
		"CF_ACCESS_TEAM_DOMAIN": "team.cloudflareaccess.com",
		"CF_ACCESS_AUD":         "aud",
		"CF_ACCESS_CLIENT_ID":   "client.access",
		"CF_ACCESS_PANEL_AUD":   "panel-aud",
		"PANEL_EMAIL":           "me@example.com",
		"DISCORD_CLIENT_ID":     "1",
		"DISCORD_CLIENT_SECRET": "ds",
		"DISCORD_OWNER_ID":      "80351110224678912",
		"PUBLIC_MCP_URL":        "https://eve-mcp.example.com/mcp",
	}
}

// load runs Load on the valid environment with overrides (key, value pairs).
func load(kv ...string) (Config, error) {
	env := validEnv()
	for i := 0; i < len(kv); i += 2 {
		env[kv[i]] = kv[i+1]
	}
	return Load(func(k string) string { return env[k] })
}

func TestLoad_Defaults(t *testing.T) {
	c, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if c.PanelListenAddr != "127.0.0.1:8090" || c.MCPListenAddr != "127.0.0.1:8091" {
		t.Errorf("listen addrs %q %q", c.PanelListenAddr, c.MCPListenAddr)
	}
	if c.DataDir != "/data" || c.RefDataURL != "https://data.everef.net/reference-data/reference-data-latest.tar.xz" {
		t.Errorf("DataDir %q RefDataURL %q", c.DataDir, c.RefDataURL)
	}
	if c.SecretKey[0] != 0x0a || c.SecretKey[31] != 0x0a {
		t.Error("secret key not decoded")
	}
	if c.PublicMCPURL != "https://eve-mcp.example.com/mcp" {
		t.Errorf("PublicMCPURL %q", c.PublicMCPURL)
	}
}

func TestLoad_MissingRequired(t *testing.T) {
	for name := range validEnv() {
		_, err := load(name, " ")
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s unset: err = %v", name, err)
		}
	}
	_, err := Load(func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "EVE_CLIENT_ID") || !strings.Contains(err.Error(), "CF_ACCESS_AUD") {
		t.Errorf("want every missing variable named, got %v", err)
	}
}

func TestLoad_BadSecretKey(t *testing.T) {
	for _, bad := range []string{"abc", strings.Repeat("ab", 31), strings.Repeat("zz", 32)} {
		_, err := load("EVE_MCP_SECRET_KEY", bad)
		if err == nil || !strings.Contains(err.Error(), "EVE_MCP_SECRET_KEY must be 64 hex characters") {
			t.Errorf("err = %v", err)
		}
		if err != nil && strings.Contains(err.Error(), bad) {
			t.Error("error repeats the key")
		}
	}
}

func TestLoad_ListenersMustDiffer(t *testing.T) {
	if _, err := load("PANEL_LISTEN_ADDR", "127.0.0.1:9000", "MCP_LISTEN_ADDR", "127.0.0.1:9000"); err == nil {
		t.Error("same address accepted")
	}
	// Port 0 asks for any free port, so two of them do not collide.
	if _, err := load("PANEL_LISTEN_ADDR", "127.0.0.1:0", "MCP_LISTEN_ADDR", "127.0.0.1:0"); err != nil {
		t.Error(err)
	}
}

func TestLoad_CallbackHostMatchesPanelHost(t *testing.T) {
	if _, err := load("EVE_CALLBACK_URL", "https://other.example.com/callback"); err == nil {
		t.Error("callback on another host accepted")
	}
}

func TestLoad_CallbackMustBeHTTPSOrLocalhost(t *testing.T) {
	if _, err := load("EVE_CALLBACK_URL", "http://192.168.1.5/callback", "PANEL_HOST", "192.168.1.5"); err == nil {
		t.Error("plain http to a LAN address accepted")
	}
	if _, err := load("EVE_CALLBACK_URL", "http://localhost:8090/callback", "PANEL_HOST", "localhost:8090"); err != nil {
		t.Error(err)
	}
	if _, err := load("EVE_CALLBACK_URL", "https://eve.example.com/elsewhere"); err == nil {
		t.Error("callback path other than /callback accepted")
	}
}

func TestLoad_TeamDomainIsAHostname(t *testing.T) {
	for _, bad := range []string{"https://team.cloudflareaccess.com", "team.cloudflareaccess.com/x"} {
		if _, err := load("CF_ACCESS_TEAM_DOMAIN", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Browsers send Host and Origin in lower case and without a default port.
func TestLoad_PanelHostWithoutDefaultPort(t *testing.T) {
	c, err := load("EVE_CALLBACK_URL", "https://eve.example.com:443/callback", "PANEL_HOST", "Eve.example.com:443")
	if err != nil || c.PanelHost != "eve.example.com" {
		t.Errorf("PanelHost %q, %v", c.PanelHost, err)
	}
	if _, err := load("EVE_CALLBACK_URL", "https://eve.example.com:443/callback"); err != nil {
		t.Error(err)
	}
}

func TestPanelOrigin(t *testing.T) {
	for callback, want := range map[string]string{
		"https://eve.example.com/callback":     "https://eve.example.com",
		"https://EVE.Example.com/callback":     "https://eve.example.com",
		"https://eve.example.com:443/callback": "https://eve.example.com",
		"http://localhost:8090/callback":       "http://localhost:8090",
	} {
		if got := (Config{EVECallbackURL: callback}).PanelOrigin(); got != want {
			t.Errorf("%s: %q, want %q", callback, got, want)
		}
	}
}

// With one Access application for both, the MCP service token would be good
// for the panel's application too.
func TestLoad_PanelHasItsOwnAccessApplication(t *testing.T) {
	if _, err := load("CF_ACCESS_PANEL_AUD", "aud"); err == nil {
		t.Error("one AUD for both accepted")
	}
	if _, err := load("PANEL_EMAIL", "everyone"); err == nil {
		t.Error("PANEL_EMAIL without an address accepted")
	}
}

func TestLoad_Discord(t *testing.T) {
	for _, bad := range []string{"myname", "12 34", "-5"} {
		if _, err := load("DISCORD_OWNER_ID", bad); err == nil {
			t.Errorf("owner %q accepted", bad)
		}
	}
}

func TestLoad_LocalPanel(t *testing.T) {
	if c, err := load("LOCAL_PANEL_URL", "http://192.168.1.10:47615"); err != nil || c.LocalPanelURL != "http://192.168.1.10:47615" || c.LocalPanelAddr() != "192.168.1.10:47615" {
		t.Errorf("%+v %v", c.LocalPanelURL, err)
	}
	if c, err := load(); err != nil || c.LocalPanelURL != "" || c.LocalPanelAddr() != "" {
		t.Errorf("on without being asked for: %v", err)
	}
	for _, bad := range []string{"http://0.0.0.0:47615", "http://8.8.8.8:47615", "http://server.lan:47615", "http://192.168.1.10", "https://192.168.1.10:47615", "http://192.168.1.10:47615/", "192.168.1.10:47615", "http://192.168.1.10:0"} {
		if _, err := load("LOCAL_PANEL_URL", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
