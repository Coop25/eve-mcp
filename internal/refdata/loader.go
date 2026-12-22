// Package refdata loads EVE Ref reference data (types, groups, skills) into
// the store.
package refdata

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"

	"github.com/ulikunitz/xz"

	"github.com/Coop25/eve-mcp/internal/store"
)

type refMeta struct {
	BuildTime string `json:"build_time"`
	SDE       struct {
		Version int64 `json:"version"`
	} `json:"sde"`
}

// build is the SDE version, falling back to the archive's build time.
func (m refMeta) build() string {
	if m.SDE.Version != 0 {
		return strconv.FormatInt(m.SDE.Version, 10)
	}
	return m.BuildTime
}

type name struct {
	EN string `json:"en"`
}

type refType struct {
	Name           name          `json:"name"`
	GroupID        int32         `json:"group_id"`
	CategoryID     int32         `json:"category_id"`
	Published      bool          `json:"published"`
	RequiredSkills map[int32]int `json:"required_skills"`
}

type refGroup struct {
	Name name `json:"name"`
}

type refSkill struct {
	Primary   int32   `json:"primary_dogma_attribute_id"`
	Secondary int32   `json:"secondary_dogma_attribute_id"`
	Rank      float64 `json:"training_time_multiplier"`
}

// Load downloads the reference-data tar.xz from url and replaces the store's
// reference data in one transaction. loaded is false when the archive's build
// is the stored one. On any error the stored data stays as it was.
func Load(ctx context.Context, hc *http.Client, url, userAgent string, st *store.Shared) (loaded bool, err error) {
	stored, err := st.RefBuild(ctx)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return false, fmt.Errorf("download reference data: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("download reference data: HTTP %d", resp.StatusCode)
	}
	xr, err := xz.NewReader(bufio.NewReaderSize(resp.Body, 1<<16))
	if err != nil {
		return false, fmt.Errorf("open xz: %w", err)
	}

	var build string
	var types []store.RefType
	var skills []store.RefSkill
	groups := map[int32]string{}
	seen := map[string]bool{}
	tr := tar.NewReader(xr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, fmt.Errorf("read tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		file := path.Base(hdr.Name)
		switch file {
		case "meta.json":
			var m refMeta
			if err = json.NewDecoder(tr).Decode(&m); err == nil && m.build() == "" {
				err = errors.New("no build identifier")
			}
			build = m.build()
			if err == nil && build == stored {
				return false, nil
			}
		case "types.json":
			err = streamEntries(tr, func(id int32, t refType) {
				if t.Name.EN != "" {
					types = append(types, store.RefType{ID: id, Name: t.Name.EN, GroupID: t.GroupID, CategoryID: t.CategoryID,
						Published: t.Published, RequiredSkills: t.RequiredSkills})
				}
			})
		case "groups.json":
			err = streamEntries(tr, func(id int32, g refGroup) { groups[id] = g.Name.EN })
		case "skills.json":
			err = streamEntries(tr, func(id int32, k refSkill) {
				skills = append(skills, store.RefSkill{ID: id, PrimaryAttr: k.Primary, SecondaryAttr: k.Secondary, Rank: int(k.Rank)})
			})
		default:
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read %s: %w", hdr.Name, err)
		}
		seen[file] = true
	}
	if !seen["meta.json"] || len(types) == 0 || len(groups) == 0 || len(skills) == 0 {
		return false, errors.New("reference data archive lacks meta.json, types, groups or skills")
	}
	for i := range types {
		types[i].GroupName = groups[types[i].GroupID]
	}
	if err := st.ReplaceRefData(ctx, build, types, skills); err != nil {
		return false, fmt.Errorf("store reference data: %w", err)
	}
	return true, nil
}

// streamEntries decodes a JSON object keyed by ID one entry at a time, since
// types.json is hundreds of megabytes.
func streamEntries[T any](r io.Reader, fn func(id int32, v T)) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return fmt.Errorf("unexpected top-level JSON token %v", tok)
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		id, err := strconv.ParseInt(key.(string), 10, 32)
		if err != nil {
			return fmt.Errorf("key %q is not an ID", key)
		}
		var v T
		if err := dec.Decode(&v); err != nil {
			return fmt.Errorf("entry %d: %w", id, err)
		}
		fn(int32(id), v)
	}
	_, err = dec.Token()
	return err
}
