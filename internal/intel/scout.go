package intel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Hole is a wormhole between Thera or Turnur and another system, as pilots of
// Signal Cartel reported it. It can be gone by now.
type Hole struct {
	HubName           string
	Type              string
	Size              string // the biggest ship: small, medium, large, xlarge or capital
	HubID, SystemID   int64
	System, Region    string
	Class             string // hs, ls, ns, c1 to c6 and so on
	HubSig, SystemSig string
	Reported, Checked time.Time
	Expires           time.Time // estimated from the type
	Finished          bool      // both sides were looked at
}

// Holes are all that are known.
type Holes struct {
	List []Hole
	Read time.Time
}

const (
	scoutLife  = 5 * time.Minute
	scoutGrace = 25 * time.Minute
	scoutMost  = 4 << 20
)

type scoutClient struct {
	url, agent string
	http       *http.Client
	now        func() time.Time
	data       shared[Holes]
}

func newScout(url, agent string, now func() time.Time) *scoutClient {
	return &scoutClient{url: url, agent: agent, http: httpClient(url, 10*time.Second), now: now}
}

// Holes reads the wormholes from Thera and Turnur. Those that must have closed
// by now are left out.
func (c *Client) Holes(ctx context.Context) (Holes, error) {
	if c.scout == nil {
		return Holes{}, ErrOff
	}
	h, err := c.scout.data.get(ctx, c.now, scoutGrace, c.scout.read)
	if err != nil {
		return Holes{}, err
	}
	open := Holes{List: []Hole{}, Read: h.Read}
	for _, x := range h.List {
		if x.Expires.After(c.now()) {
			open.List = append(open.List, x)
		}
	}
	return open, nil
}

func (s *scoutClient) read(ctx context.Context) (h Holes, until time.Time, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return h, until, err
	}
	req.Header.Set("User-Agent", s.agent)
	req.Header.Set("Accept", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return h, until, unanswered(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return h, until, fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := readAll(resp.Body, scoutMost)
	if err != nil {
		return h, until, err
	}
	var list []struct {
		Kind      string    `json:"signature_type"`
		Created   time.Time `json:"created_at"`
		Updated   time.Time `json:"updated_at"`
		Completed bool      `json:"completed"`
		Type      string    `json:"wh_type"`
		Size      string    `json:"max_ship_size"`
		Expires   time.Time `json:"expires_at"`
		OutID     int64     `json:"out_system_id"`
		OutName   string    `json:"out_system_name"`
		OutSig    string    `json:"out_signature"`
		InID      int64     `json:"in_system_id"`
		InName    string    `json:"in_system_name"`
		InClass   string    `json:"in_system_class"`
		InRegion  string    `json:"in_region_name"`
		InSig     string    `json:"in_signature"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return h, until, fmt.Errorf("the answer is not what was expected")
	}
	h.Read = s.now()
	for _, l := range list {
		if l.Kind != "wormhole" || l.OutID == 0 || l.InID == 0 || l.Expires.IsZero() {
			continue
		}
		h.List = append(h.List, Hole{HubName: l.OutName, HubID: l.OutID, HubSig: l.OutSig, SystemID: l.InID, System: l.InName, SystemSig: l.InSig,
			Region: l.InRegion, Class: l.InClass, Type: l.Type, Size: l.Size, Reported: l.Created, Checked: l.Updated, Expires: l.Expires, Finished: l.Completed})
	}
	return h, s.now().Add(scoutLife), nil
}
