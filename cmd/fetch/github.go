package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jimeh/mediabox/internal/embedded"
)

const repository = "jimeh/mediabox"

// requestTime limits each request, with the redirects and the body.
const requestTime = 5 * time.Minute

// maxListing limits the description of a release.
const maxListing = 4 << 20

// github downloads the assets of a release.
type github struct {
	web, api string // without a path
	release  string // the tag
	token    string // empty if there is none
	limit    int64  // the largest size of an asset

	// ids are those of the assets by their names, once the API was asked.
	ids map[string]int64
}

// errNotFound means that the server answered with 404.
var errNotFound = errors.New("not found")

// assetName returns the name that a file has in the release. For
// "linux_amd64/mediabox.gz" that is "mediabox_linux_amd64.gz".
// scripts/release-files.sh gives the files the same names.
func assetName(path string) string {
	if path == embedded.ModulePath {
		return "mediabox.wasm.gz"
	}
	platform, file, _ := strings.Cut(path, "/")
	name, ending, _ := strings.Cut(file, ".")
	return name + "_" + platform + "." + ending
}

// download returns the file with this path. Without a token it only works if the
// repository is public, and with one it still tries that first.
func (g *github) download(ctx context.Context, path string) ([]byte, error) {
	name := assetName(path)
	data, err := g.get(ctx, http.DefaultTransport,
		g.web+"/"+repository+"/releases/download/"+g.release+"/"+name, "", g.limit)
	if errors.Is(err, errNotFound) && g.token != "" {
		data, err = g.downloadPrivate(ctx, name)
	}
	if errors.Is(err, errNotFound) {
		return nil, fmt.Errorf("github.com/%s has no release %s with the file %s, or this may not read it: "+
			"as long as the repository is private, GH_TOKEN has to be a token that can. "+
			"With -from, fetch takes files that were built locally", repository, g.release, name)
	}
	if err != nil {
		return nil, fmt.Errorf("%s of the release %s: %w", name, g.release, err)
	}
	return data, nil
}

// downloadPrivate asks the API with the token.
func (g *github) downloadPrivate(ctx context.Context, name string) ([]byte, error) {
	transport := withToken{token: g.token, api: g.api}
	if g.ids == nil {
		listing, err := g.get(ctx, transport,
			g.api+"/repos/"+repository+"/releases/tags/"+g.release, "application/vnd.github+json", maxListing)
		if err != nil {
			return nil, err
		}
		var release struct {
			Assets []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"assets"`
		}
		if json.Unmarshal(listing, &release) != nil {
			return nil, errors.New("the answer of the API is not valid")
		}
		g.ids = map[string]int64{}
		for _, asset := range release.Assets {
			g.ids[asset.Name] = asset.ID
		}
	}
	id, ok := g.ids[name]
	if !ok {
		return nil, errNotFound
	}
	return g.get(ctx, transport,
		g.api+"/repos/"+repository+"/releases/assets/"+strconv.FormatInt(id, 10), "application/octet-stream", g.limit)
}

// get returns the body of an answer. Its errors do not have the address, because
// that of a redirect can contain a key.
func (g *github) get(
	ctx context.Context, transport http.RoundTripper, address, accept string, limit int64,
) (body []byte, err error) {
	defer func() {
		var of *url.Error
		if errors.As(err, &of) {
			err = of.Err
		}
	}()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		request.Header.Set("Accept", accept)
	}
	// Otherwise the client could unpack a file that has to stay packed.
	request.Header.Set("Accept-Encoding", "identity")
	client := http.Client{Transport: transport, Timeout: requestTime}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }() // it was only read
	switch {
	case response.StatusCode == http.StatusNotFound:
		return nil, errNotFound
	case response.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the server answered with %d %s",
			response.StatusCode, http.StatusText(response.StatusCode))
	case response.ContentLength > limit:
		return nil, errTooLarge
	}
	return readUpTo(response.Body, limit)
}

// withToken adds the token to requests for the API, and to no others. The client
// does not know the token, so it cannot take it along to where a redirect goes.
type withToken struct{ token, api string }

func (w withToken) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme+"://"+request.URL.Host == w.api {
		request = request.Clone(request.Context())
		request.Header.Set("Authorization", "Bearer "+w.token)
	}
	return http.DefaultTransport.RoundTrip(request)
}

var errTooLarge = errors.New("the file is too large")

func readUpTo(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, err
}
