// Command fetch gets the built files of this version of mediabox, checks them,
// and writes them into the current folder, together with Go files that embed them
// as "var Files embed.FS" for mediabox.Config.Files. A project calls it from a
// package that has nothing else in it:
//
//	//go:generate go run github.com/jimeh/mediabox/cmd/fetch -platforms linux/amd64,darwin/arm64
//
// On other platforms than those, Files only has the module, which wazero runs.
//
// The files are assets of a GitHub release. While the repository is private,
// GH_TOKEN or GITHUB_TOKEN has to be a token that can read it. With -from, they
// come from a folder instead, such as internal/embedded/files after a build.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"go/token"
	"io"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/jimeh/mediabox/internal/embedded"
)

func main() {
	c := command{
		folder: ".", sum: embedded.PackedSum, limit: embedded.MaxSize,
		github: github{web: "https://github.com", api: "https://api.github.com", release: embedded.Release()},
	}
	os.Exit(c.main(context.Background(), os.Args[1:], os.Getenv, os.Stderr))
}

// command writes the files into a folder.
type command struct {
	folder string
	// sum returns the SHA-256 that the file with this path must have.
	sum func(path string) ([32]byte, error)
	// limit is the largest size of a file.
	limit  int64
	github github
}

// options are the arguments, which were checked.
type options struct {
	platforms []string // in the order of embedded.Platforms
	from      string
	name      string // of the package
}

// main returns the exit code.
func (c command) main(ctx context.Context, arguments []string, env func(string) string, out io.Writer) int {
	messages := log.New(out, "fetch: ", 0)
	o, err := parse(arguments, env, out)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		messages.Print(err)
		return 2
	}
	get := func(ctx context.Context, path string) ([]byte, error) { return c.copyOf(o.from, path) }
	if o.from == "" {
		c.github.token = env("GH_TOKEN")
		if c.github.token == "" {
			c.github.token = env("GITHUB_TOKEN")
		}
		c.github.limit = c.limit
		get = c.github.download
	}
	got, err := c.run(ctx, o, get)
	if err != nil {
		messages.Print(err)
		return 1
	}
	how := "already there"
	if got > 0 && o.from != "" {
		how = fmt.Sprintf("%d copied from %s", got, o.from)
	} else if got > 0 {
		how = fmt.Sprintf("%d downloaded", got)
	}
	messages.Printf("the files of release %s are ready for %s (%s)", c.github.release, strings.Join(o.platforms, ", "), how)
	return 0
}

func parse(arguments []string, env func(string) string, out io.Writer) (options, error) {
	var o options
	flags := flag.NewFlagSet("fetch", flag.ContinueOnError)
	// main prints the error, and the usage only if it was asked for.
	flags.SetOutput(io.Discard)
	list := flags.String("platforms", strings.Join(embedded.Platforms, ","), "the `platforms` whose native program is needed")
	flags.StringVar(&o.from, "from", "", "a `folder` to take the files from, instead of the release")
	flags.StringVar(&o.name, "package", env("GOPACKAGE"), "the `name` of the package to write, which go generate knows")
	if err := flags.Parse(arguments); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(out)
			flags.Usage()
		}
		return o, err
	}
	if o.from == "" {
		// go generate makes this of a variable that is not set. The release is only
		// meant if the flag is not there at all.
		given := false
		flags.Visit(func(f *flag.Flag) { given = given || f.Name == "from" })
		if given {
			return o, errors.New("-from names no folder")
		}
	}
	if flags.NArg() > 0 {
		return o, fmt.Errorf("%q is not a flag", flags.Arg(0))
	}
	if *list == "" {
		return o, errors.New("-platforms names no platform")
	}
	wanted := strings.Split(*list, ",")
	for _, platform := range wanted {
		if !slices.Contains(embedded.Platforms, platform) {
			return o, fmt.Errorf("the platform %q is not one of %s", platform, strings.Join(embedded.Platforms, ", "))
		}
	}
	for _, platform := range embedded.Platforms {
		if slices.Contains(wanted, platform) {
			o.platforms = append(o.platforms, platform)
		}
	}
	if o.name == "" {
		return o, errors.New("run this with go generate, or name the package with -package")
	}
	if !token.IsIdentifier(o.name) || o.name == "_" {
		return o, fmt.Errorf("%q cannot be the name of a package", o.name)
	}
	return o, nil
}
