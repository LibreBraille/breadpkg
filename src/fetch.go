package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

func cacheDir() (string, error) {
	if d := os.Getenv("BREADPKG_CACHE"); d != "" {
		return d, nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "breadpkg"), nil
}

// download returns the bytes at url, reading and filling the cache by sha256
// when one is known.
func download(rawURL, want string) ([]byte, error) {
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	if want != "" {
		if data, err := os.ReadFile(filepath.Join(cache, want)); err == nil && sum(data) == want {
			return data, nil
		}
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "file") {
		return nil, fmt.Errorf("unsupported source url %q", rawURL)
	}
	var data []byte
	if u.Scheme == "file" {
		p := u.Path
		if runtime.GOOS == "windows" {
			p = strings.TrimPrefix(p, "/") // file:///C:/dir/x becomes C:/dir/x
		}
		data, err = os.ReadFile(filepath.FromSlash(p))
	} else {
		client := &http.Client{Timeout: 5 * time.Minute}
		var resp *http.Response
		if resp, err = client.Get(rawURL); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				return nil, fmt.Errorf("%s: %s", rawURL, resp.Status)
			}
			data, err = io.ReadAll(resp.Body)
		}
	}
	if err != nil {
		return nil, err
	}
	if want != "" && sum(data) != want {
		return nil, fmt.Errorf("%s: sha256 is %s, recipe says %s", rawURL, sum(data), want)
	}
	if err := os.MkdirAll(cache, 0o755); err == nil {
		os.WriteFile(filepath.Join(cache, sum(data)), data, 0o644)
	}
	return data, nil
}

// FetchSources downloads and verifies each source, then unpacks it into srcDir.
// Tarballs extract as they are; other files are copied under their own name.
// It returns url -> sha256 for the build record.
func FetchSources(r *Recipe, srcDir string) (map[string]string, error) {
	got := map[string]string{}
	for _, s := range r.Sources {
		if s.SHA256 == "" {
			return nil, fmt.Errorf("source %s has no sha256 (run breadpkg checksum)", s.URL)
		}
		data, err := download(s.URL, string(s.SHA256))
		if err != nil {
			return nil, err
		}
		got[s.URL] = sum(data)
		dest := srcDir
		if s.Dir != "" {
			dest = filepath.Join(srcDir, filepath.FromSlash(s.Dir))
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return nil, err
			}
		}
		name := path.Base(strings.SplitN(s.URL, "?", 2)[0])
		if strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz") {
			if err := extractTarGz(data, dest, s.Strip); err != nil {
				return nil, fmt.Errorf("%s: %w", s.URL, err)
			}
			continue
		}
		if err := os.WriteFile(filepath.Join(dest, name), data, 0o644); err != nil {
			return nil, err
		}
	}
	return got, nil
}

// extractTarGz unpacks a tarball into dest. strip drops that many leading path
// components from every entry, like tar --strip-components; entries with
// nothing left are skipped.
func extractTarGz(data []byte, dest string, strip int) error {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		clean := path.Clean(h.Name)
		if clean == "." {
			continue
		}
		if strip > 0 {
			parts := strings.Split(clean, "/")
			if len(parts) <= strip {
				continue
			}
			clean = path.Clean(strings.Join(parts[strip:], "/"))
		}
		if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("unsafe path in archive: %s", h.Name)
		}
		target := filepath.Join(dest, filepath.FromSlash(clean))
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				var b []byte
				if b, err = io.ReadAll(tr); err == nil {
					err = os.WriteFile(target, b, os.FileMode(h.Mode&0o777)|0o600)
				}
			}
		}
		// Symlinks and special files are skipped: recipes build from regular files.
		if err != nil {
			return err
		}
	}
}

// Checksum fills in every source sha256 in package.yaml, keeping the file's
// comments and layout.
func Checksum(dir string) error {
	file := filepath.Join(dir, "package.yaml")
	text, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 {
		return errors.New("empty package.yaml")
	}
	var sources *yaml.Node
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "sources" {
			sources = root.Content[i+1]
		}
	}
	if sources == nil {
		fmt.Println("no sources")
		return nil
	}
	lines := strings.Split(string(text), "\n")
	for _, item := range sources.Content {
		var srcURL string
		var hash *yaml.Node
		for i := 0; i+1 < len(item.Content); i += 2 {
			switch item.Content[i].Value {
			case "url":
				srcURL = item.Content[i+1].Value
			case "sha256":
				hash = item.Content[i+1]
			}
		}
		if hash == nil {
			return fmt.Errorf("source %s needs a sha256 line (sha256: \"\")", srcURL)
		}
		data, err := download(srcURL, "")
		if err != nil {
			return err
		}
		line := lines[hash.Line-1]
		col := hash.Column - 1
		end := col + len(hash.Value) + 2
		if hash.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) == 0 {
			return fmt.Errorf("line %d: sha256 must be a quoted string", hash.Line)
		}
		lines[hash.Line-1] = line[:col] + `"` + sum(data) + `"` + line[end:]
		fmt.Printf("%s  %s\n", sum(data), srcURL)
	}
	return os.WriteFile(file, []byte(strings.Join(lines, "\n")), 0o644)
}
