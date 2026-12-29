// Command notices writes THIRD-PARTY-LICENSES for the Debian package: the
// license texts of every Go module compiled into arilboxd, of the Go standard
// library, and of every npm package bundled into the web UI. It fails when a
// component has no license file, so nothing ships without its notice.
//
// Usage (from the repository root, after building the web UI with
// ARILBOX_BUNDLED_LIST set):
//
//	go run ./scripts/notices -npm-list web/bundled.json -o build/THIRD-PARTY-LICENSES
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// licenseFile matches the files that carry a component's license or notice.
var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice)(\.(md|txt))?$`)

// npmName is a valid (possibly scoped) npm package name.
var npmName = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)

type component struct {
	name, version, kind string
	files               []string // license file paths
}

func main() {
	pkg := flag.String("pkg", "./cmd/arilboxd", "Go package whose dependencies are listed")
	npmList := flag.String("npm-list", "", "JSON list of bundled npm packages (from the web build)")
	webDir := flag.String("web", "web", "web directory holding node_modules")
	extra := flag.String("licenses", "scripts/notices/licenses", "license texts for npm packages that ship none, as <name>@<version>.txt")
	out := flag.String("o", "", "output file (default stdout)")
	flag.Parse()
	if err := run(*pkg, *npmList, *webDir, *extra, *out); err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func run(pkg, npmList, webDir, extra, out string) error {
	comps, err := goComponents(pkg)
	if err != nil {
		return err
	}
	if npmList != "" {
		npm, err := npmComponents(npmList, webDir, extra)
		if err != nil {
			return err
		}
		comps = append(comps, npm...)
	}
	var buf bytes.Buffer
	buf.WriteString("Third-party software included in Arilbox\n")
	buf.WriteString("========================================\n\n")
	buf.WriteString("The arilboxd binary contains the Go modules below and the Go standard library;\n")
	buf.WriteString("its embedded web UI contains the npm packages below. Their license texts follow.\n\n")
	for _, c := range comps {
		fmt.Fprintf(&buf, "  %-6s %s %s\n", c.kind, c.name, c.version)
	}
	for _, c := range comps {
		fmt.Fprintf(&buf, "\n\n%s\n%s %s (%s)\n%s\n", strings.Repeat("-", 78), c.name, c.version, c.kind, strings.Repeat("-", 78))
		for _, f := range c.files {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			fmt.Fprintf(&buf, "\n[%s]\n\n%s\n", filepath.Base(f), bytes.TrimSpace(b))
		}
	}
	if out == "" {
		_, err = io.Copy(os.Stdout, &buf)
		return err
	}
	return os.WriteFile(out, buf.Bytes(), 0o644)
}

// goComponents lists the modules of pkg's dependencies, and the standard
// library, with their license files.
func goComponents(pkg string) ([]component, error) {
	cmd := exec.Command("go", "list", "-deps", "-json=Module,Standard", pkg)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	type module struct {
		Path, Version, Dir string
		Main               bool
	}
	seen := map[string]bool{}
	var out []component
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var p struct {
			Standard bool
			Module   *module
		}
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if p.Module == nil || p.Module.Main || seen[p.Module.Path] {
			continue
		}
		seen[p.Module.Path] = true
		files, err := licenseFiles(p.Module.Dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Module.Path, err)
		}
		out = append(out, component{name: p.Module.Path, version: p.Module.Version, kind: "go", files: files})
	}
	slices.SortFunc(out, func(a, b component) int { return strings.Compare(a.name, b.name) })

	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOROOT: %w", err)
	}
	ver, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOVERSION: %w", err)
	}
	files, err := licenseFiles(strings.TrimSpace(string(root)))
	if err != nil {
		return nil, fmt.Errorf("go standard library: %w", err)
	}
	std := component{name: "Go standard library", version: strings.TrimSpace(string(ver)), kind: "go", files: files}
	return append([]component{std}, out...), nil
}

// npmComponents reads the bundled package list and each package's version
// and license files from node_modules. A package that ships no license file
// needs a reviewed text in extra named <name>@<version>.txt (a scoped name
// with "__" for "/"); keying it by version makes an upgrade fail until the
// license is checked again.
func npmComponents(list, webDir, extra string) ([]component, error) {
	data, err := os.ReadFile(list)
	if err != nil {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		return nil, fmt.Errorf("%s: %w", list, err)
	}
	var out []component
	for _, n := range names {
		if !npmName.MatchString(n) {
			return nil, fmt.Errorf("invalid npm package name %q", n)
		}
		dir := filepath.Join(webDir, "node_modules", filepath.FromSlash(n))
		var meta struct{ Version string }
		b, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &meta); err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		files, err := licenseFiles(dir)
		if err != nil {
			kept := filepath.Join(extra, strings.ReplaceAll(n, "/", "__")+"@"+meta.Version+".txt")
			if st, serr := os.Stat(kept); serr != nil || !st.Mode().IsRegular() {
				return nil, fmt.Errorf("%s %s: %w, and no reviewed license text at %s", n, meta.Version, err, kept)
			}
			files = []string{kept}
		}
		out = append(out, component{name: n, version: meta.Version, kind: "npm", files: files})
	}
	return out, nil
}

// licenseFiles returns the license and notice files directly in dir.
func licenseFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if e.Type().IsRegular() && licenseFile.MatchString(e.Name()) {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no license file in %s", dir)
	}
	return files, nil
}
