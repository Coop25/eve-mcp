package security

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"sync/atomic"
	"time"
)

// ChatGPTRanges is where OpenAI publishes the addresses ChatGPT calls MCP
// servers from.
const ChatGPTRanges = "https://openai.com/chatgpt-connectors.json"

const (
	maxRangesBytes = 1 << 20
	// A wider network than these is a mistake, or lets too many others in.
	minBits4, minBits6 = 16, 32
)

// firstRanges is the list as it was when this program was written, for until
// the first Refresh.
//
//go:embed chatgpt-connectors.json
var firstRanges []byte

// claudeRanges are the addresses Claude calls MCP servers from:
// https://platform.claude.com/docs/en/api/ip-addresses
var claudeRanges = []netip.Prefix{netip.MustParsePrefix("160.79.104.0/21"), netip.MustParsePrefix("153.61.208.0/20")}

// Clouds are the addresses of ChatGPT and Claude on the web, which many people
// share and which are not all in the home country. A nil one has none.
type Clouds struct {
	url     string
	hc      *http.Client
	chatGPT atomic.Pointer[[]netip.Prefix]
}

// NewClouds begins with the list built in. Refresh reads the one at url.
func NewClouds(url string, hc *http.Client) *Clouds {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	l, err := parseRanges(firstRanges)
	if err != nil {
		panic("security: the built-in list of addresses: " + err.Error())
	}
	c := &Clouds{url: url, hc: hc}
	c.chatGPT.Store(&l)
	return c
}

// Has reports whether ip is one of them.
func (c *Clouds) Has(ip netip.Addr) bool {
	if c == nil {
		return false
	}
	ip = ip.Unmap()
	for _, l := range [][]netip.Prefix{claudeRanges, *c.chatGPT.Load()} {
		for _, p := range l {
			if p.Contains(ip) {
				return true
			}
		}
	}
	return false
}

// Refresh reads ChatGPT's list anew. After an error the old one still holds.
func (c *Clouds) Refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return err
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxRangesBytes+1))
	if err != nil {
		return err
	}
	if len(b) > maxRangesBytes {
		return errors.New("the list is too long")
	}
	l, err := parseRanges(b)
	if err != nil {
		return err
	}
	c.chatGPT.Store(&l)
	return nil
}

func parseRanges(b []byte) ([]netip.Prefix, error) {
	var list struct {
		Prefixes []struct {
			V4 string `json:"ipv4Prefix"`
			V6 string `json:"ipv6Prefix"`
		} `json:"prefixes"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	if len(list.Prefixes) == 0 {
		return nil, errors.New("the list is empty")
	}
	var l []netip.Prefix
	for _, e := range list.Prefixes {
		text := e.V4
		if text == "" {
			text = e.V6
		}
		p, err := netip.ParsePrefix(text)
		if err != nil {
			return nil, err
		}
		if (e.V4 != "") == (e.V6 != "") || p.Addr().Is4() != (e.V4 != "") {
			return nil, fmt.Errorf("%q and %q are not one address range", e.V4, e.V6)
		}
		if a := p.Addr(); a.Is4In6() || a.Is4() && p.Bits() < minBits4 || a.Is6() && p.Bits() < minBits6 {
			return nil, fmt.Errorf("%s is too wide", p)
		}
		l = append(l, p)
	}
	return l, nil
}
