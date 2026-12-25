package dogma

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const (
	dataFile      = "sde.dat"
	versionFile   = "sde.version"
	tempPattern   = "sde-*.tmp"
	dataInArchive = "package/dist/sde.dat"

	maxMeta     = 1 << 20
	maxData     = 64 << 20  // of the archive, and of the file in it
	maxUnpacked = 256 << 20 // of all that is read of the archive
)

// Update looks for newer ship data at url, the metadata of an npm package, and
// loads it. loaded is false when what is there is in use already. On any error
// the old data stays, here and on disk.
func (e *Engine) Update(ctx context.Context, hc *http.Client, url, userAgent string) (loaded bool, err error) {
	version, tarball, sum, err := latest(ctx, hc, url, userAgent)
	if err != nil {
		return false, err
	}
	e.turn <- struct{}{}
	same := e.build != 0 && e.version == version
	<-e.turn
	if same {
		return false, nil
	}
	data, err := e.download(ctx, hc, tarball, userAgent, sum)
	if err != nil {
		return false, err
	}
	in, err := e.instance(ctx, data)
	if err != nil {
		return false, err
	}
	if err = in.try(ctx); err == nil {
		err = e.keep(data, version)
	}
	if err != nil {
		return false, errors.Join(err, in.module.Close(context.WithoutCancel(ctx)))
	}
	e.turn <- struct{}{}
	old := e.current
	e.current, e.build, e.version, e.catalog = in, in.build, version, in.catalog
	<-e.turn
	if old != nil {
		_ = old.module.Close(context.WithoutCancel(ctx))
	}
	return true, nil
}

func get(ctx context.Context, hc *http.Client, url, userAgent string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download ship data: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("download ship data: HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

func latest(ctx context.Context, hc *http.Client, from, userAgent string) (version, tarball string, sum []byte, err error) {
	resp, err := get(ctx, hc, from, userAgent)
	if err != nil {
		return "", "", nil, err
	}
	defer resp.Body.Close()
	var m struct {
		Version string `json:"version"`
		Dist    struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMeta)).Decode(&m); err != nil {
		return "", "", nil, fmt.Errorf("read the version of the ship data: %w", err)
	}
	b64, ok := strings.CutPrefix(m.Dist.Integrity, "sha512-")
	sum, err = base64.StdEncoding.DecodeString(b64)
	if !ok || err != nil || len(sum) != sha512.Size || m.Version == "" {
		return "", "", nil, errors.New("the ship data comes without a version or SHA-512")
	}
	a, err := url.Parse(from)
	if err != nil {
		return "", "", nil, err
	}
	b, err := url.Parse(m.Dist.Tarball)
	if err != nil || a.Scheme != b.Scheme || a.Host != b.Host {
		return "", "", nil, errors.New("the ship data is said to be on another server")
	}
	return m.Version, m.Dist.Tarball, sum, nil
}

// download returns the data out of the archive, once its checksum is right.
func (e *Engine) download(ctx context.Context, hc *http.Client, tarball, userAgent string, sum []byte) (data []byte, err error) {
	resp, err := get(ctx, hc, tarball, userAgent)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	f, err := os.CreateTemp(e.dir, tempPattern)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close(), os.Remove(f.Name())) }()
	h := sha512.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxData+1))
	if err != nil {
		return nil, fmt.Errorf("download ship data: %w", err)
	}
	if n > maxData {
		return nil, errors.New("the archive of the ship data is too big")
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), sum) != 1 {
		return nil, errors.New("the ship data has another SHA-512 than announced")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return unpack(f)
}

func unpack(r io.Reader) ([]byte, error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("unpack ship data: %w", err)
	}
	t := tar.NewReader(io.LimitReader(z, maxUnpacked))
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("the archive of the ship data lacks %s", dataInArchive)
		}
		if err != nil {
			return nil, fmt.Errorf("unpack ship data: %w", err)
		}
		if h.Name != dataInArchive || h.Typeflag != tar.TypeReg {
			continue
		}
		if h.Size > maxData {
			return nil, errors.New("the ship data is too big")
		}
		data, err := io.ReadAll(t)
		if err != nil {
			return nil, fmt.Errorf("unpack ship data: %w", err)
		}
		return data, nil
	}
}

// try calculates a ship that has always been there.
func (in *instance) try(ctx context.Context) error {
	input, err := json.Marshal(Request{Fit: "[Rifter, Test]\n", ShipStats: []string{"ehp"}})
	if err != nil {
		return err
	}
	out, err := in.check(ctx, input)
	if err != nil {
		return err
	}
	r, err := parse(out)
	if err != nil {
		return err
	}
	if r.Ship.Stats["ehp"] <= 0 {
		return errors.New("dogma: the engine can't use this ship data")
	}
	return nil
}

// keep puts the data on disk. Cut short between the two files, the old version
// stays noted and the next Update downloads it again.
func (e *Engine) keep(data []byte, version string) error {
	for _, f := range []struct {
		name string
		body []byte
	}{{dataFile, data}, {versionFile, []byte(version)}} {
		if err := e.replace(f.name, f.body); err != nil {
			return fmt.Errorf("keep ship data: %w", err)
		}
	}
	return nil
}

func (e *Engine) replace(name string, body []byte) error {
	f, err := os.CreateTemp(e.dir, tempPattern)
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), e.file(name))
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return nil
}
