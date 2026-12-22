package mcpserver

import (
	"context"
	"errors"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const refreshAtOnce = 6

// refreshAll brings endpoints of several characters up to date, several at a
// time. Call it before reading many of them.
func (d *deps) refreshAll(ctx context.Context, chars []store.Character, endpoints ...string) {
	var g errgroup.Group
	g.SetLimit(refreshAtOnce)
	for _, c := range chars {
		for _, ep := range endpoints {
			g.Go(func() error {
				_ = d.esi.EnsureFresh(ctx, c.ID, ep) // data_as_of tells
				return nil
			})
		}
	}
	_ = g.Wait()
}

// loadDoc brings an endpoint up to date as far as refreshBudget allows, and
// returns its document and data_as_of. A userError says what the person has to
// do when there is none.
func loadDoc[T any](ctx context.Context, d *deps, c store.Character, endpoint string) (v T, asOf string, err error) {
	if err := d.available(c, endpoint); err != nil {
		return v, never, err
	}
	rctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	if asOf, err = d.refresh(rctx, c.ID, endpoint); err != nil {
		return v, never, err
	}
	_, err = d.st.Document(ctx, c.ID, endpoint, &v)
	if errors.Is(err, store.ErrNotFound) {
		err = d.missing(ctx, c, endpoint)
	}
	return v, asOf, err
}

// available is a userError when a character's option is off.
func (d *deps) available(c store.Character, endpoint string) error {
	ep, ok := syncer.Find(endpoint)
	if ok && !perms.On(c, ep.Option) {
		return optionOff(c, ep.Option)
	}
	return nil
}

func optionOff(c store.Character, option string) error {
	return userErrorf("%s does not have this turned on (%s); its user can do that on the eve-mcp panel", security.Sanitize(c.Name), strings.ReplaceAll(option, "_", " "))
}

// missing says why an endpoint has no data of a character.
func (d *deps) missing(ctx context.Context, c store.Character, endpoint string) error {
	name := security.Sanitize(c.Name)
	ep, ok := syncer.Find(endpoint)
	switch {
	case ok && (c.TokenStatus == store.TokenRevoked || ep.Scope != "" && !slices.Contains(c.Scopes, ep.Scope)):
		return userErrorf("%s has to be authorized again on the eve-mcp panel first: EVE has not given permission for this", name)
	case ok && !syncer.Applies(ctx, d.st, c, ep):
		return userErrorf("%s does not have the role in its corporation that this needs", name)
	}
	return userErrorf("this has not been synced for %s yet; try again in a minute", name)
}
