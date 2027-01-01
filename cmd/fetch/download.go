package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// downloads is where GitHub has the assets, by the tag of their release.
const downloads = "https://github.com/jimeh/mediabox/releases/download"

// downloadTime limits each download, with its redirects.
const downloadTime = 5 * time.Minute

//go:embed assets.txt
var assetList string

// assets has the name in the release for each path. scripts/release-files.sh reads
// the same list.
var assets = func() map[string]string {
	names := map[string]string{}
	for line := range strings.Lines(assetList) {
		path, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		names[path] = name
	}
	return names
}()

// download returns the file with this path from the release. Its errors do not
// have the address, because that of a redirect can contain a key.
func (c command) download(ctx context.Context, path string) (data []byte, err error) {
	name := assets[path]
	defer func() {
		var of *url.Error
		if errors.As(err, &of) {
			err = of.Err
		}
		if err != nil {
			err = fmt.Errorf("%s of the release %s: %w", name, c.release, err)
		}
	}()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.downloads+"/"+c.release+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	// Otherwise the client could unpack a file that has to stay packed.
	request.Header.Set("Accept-Encoding", "identity")
	client := http.Client{Timeout: downloadTime}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }() // it was only read
	switch {
	case response.StatusCode == http.StatusNotFound:
		return nil, errors.New("there is no such release or file. " +
			"Every version of mediabox has its files, but other commits may not. " +
			"Use a version, or -from with files that were built locally")
	case response.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the server answered with %d %s",
			response.StatusCode, http.StatusText(response.StatusCode))
	case response.ContentLength > c.limit:
		return nil, errTooLarge
	}
	return readUpTo(response.Body, c.limit)
}

var errTooLarge = errors.New("the file is too large")

func readUpTo(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, err
}
