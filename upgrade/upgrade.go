//go:build !cgo && upgrade && ignore
// +build !cgo,upgrade,ignore

package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

func download(prefix string) (url string, content []byte, err error) {
	resp, err := http.Get("https://www.sqlite.org/download.html")
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("downloading download.html: %s", resp.Status)
	}

	b, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		return "", nil, err
	}
	html := string(b)
	start := strings.Index(html, `<!-- Download product data for scripts to read`)
	if start == -1 {
		return "", nil, errors.New("Unable to find download section on sqlite.org")
	}
	html = html[start:]
	end := strings.Index(html, `-->`)
	if end == -1 {
		return "", nil, errors.New("Unable to find download section on sqlite.org")
	}
	html = html[:end]
	for _, line := range strings.Split(html, "\n") {
		if strings.Contains(line, prefix) {
			if tok := strings.Split(line, ","); len(tok) >= 5 {
				url = fmt.Sprintf("https://www.sqlite.org/%s", tok[2])
				break
			}
		}
	}

	if url == "" {
		return "", nil, fmt.Errorf("Unable to find prefix '%s' on sqlite.org", prefix)
	}

	fmt.Printf("Downloading %v\n", url)
	resp, err = http.Get(url)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("downloading %s: %s", url, resp.Status)
	}

	// Ready Body Content
	content, err = ioutil.ReadAll(resp.Body)
	if err != nil {
		return "", nil, err
	}

	return url, content, nil
}

// archiveVersion returns the version number in an archive URL such as
// https://www.sqlite.org/2026/sqlite-src-3550000.zip.
func archiveVersion(url string) string {
	name := strings.TrimSuffix(path.Base(url), ".zip")
	return name[strings.LastIndex(name, "-")+1:]
}

// readZipFile returns the content of name, relative to the top directory of
// the sqlite-src zip r.
func readZipFile(r *zip.Reader, name string) ([]byte, error) {
	for _, zf := range r.File {
		_, rel, ok := strings.Cut(zf.Name, "/")
		if !ok || rel != name {
			continue
		}
		zr, err := zf.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(zr)
		zr.Close()
		return b, err
	}
	return nil, fmt.Errorf("%s not found in sqlite-src", name)
}

// buildVec1 returns ext/vec1/vec1.c from the SQLite source tree, prepared
// for sqlite3-vec1.h, which sqlite3_opt_vec1_*.c include.
func buildVec1(rSource *zip.Reader) ([]byte, error) {
	version, err := readZipFile(rSource, "VERSION")
	if err != nil {
		return nil, err
	}
	vec1, err := readZipFile(rSource, "ext/vec1/vec1.c")
	if err != nil {
		return nil, err
	}
	// Build against the bundled header, or the system one with libsqlite3,
	// like the rest of the package.
	const include = "#include \"sqlite3.h\"\n"
	if bytes.Count(vec1, []byte(include)) != 1 {
		return nil, fmt.Errorf("vec1.c: expected one %q", strings.TrimSpace(include))
	}
	vec1 = bytes.Replace(vec1, []byte(include), []byte("#ifndef USE_LIBSQLITE3\n#include \"sqlite3-binding.h\"\n#else\n#include <sqlite3.h>\n#endif\n"), 1)
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "/* Imported from sqlite/ext/vec1/vec1.c (SQLite %s).\n", strings.TrimSpace(string(version)))
	buf.WriteString("** Do not edit; included by sqlite3_opt_vec1_*.c. */\n")
	buf.Write(vec1)
	return buf.Bytes(), nil
}

func mergeFile(src string, dst string) error {
	// Open destination
	fdst, err := os.OpenFile(dst, os.O_APPEND|os.O_WRONLY, 0666)
	if err != nil {
		return err
	}

	// Read source content
	content, err := ioutil.ReadFile(src)
	if err != nil {
		fdst.Close()
		return err
	}

	// Add Additional newline
	if _, err := fdst.WriteString("\n"); err != nil {
		fdst.Close()
		return err
	}

	fmt.Printf("Merging: %s into %s\n", src, dst)
	if _, err = fdst.Write(content); err != nil {
		fdst.Close()
		return err
	}

	// Close may surface deferred write errors; the source must survive
	// unless the merge fully reached the destination.
	if err := fdst.Close(); err != nil {
		return err
	}

	// Only remove the source once it has been merged successfully.
	fmt.Printf("Removing: %s\n", src)
	return os.Remove(src)
}

func main() {
	fmt.Println("Go-SQLite3 Upgrade Tool")

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		log.Fatal("could not get current file info")
	}
	basedir := filepath.Dir(filepath.Dir(file))

	// Download Amalgamation
	amalgamationURL, amalgamation, err := download("sqlite-amalgamation-")
	if err != nil {
		log.Fatalf("Failed to download: sqlite-amalgamation; %s", err)
	}

	// Download Source
	sourceURL, source, err := download("sqlite-src-")
	if err != nil {
		log.Fatalf("Failed to download: sqlite-src; %s", err)
	}

	// Each download reads download.html again, so a release published in
	// between could pair different versions.
	if a, s := archiveVersion(amalgamationURL), archiveVersion(sourceURL); a == "" || a != s {
		log.Fatalf("Archive versions differ: %s and %s", amalgamationURL, sourceURL)
	}

	// Create Amalgamation Zip Reader
	rAmalgamation, err := zip.NewReader(bytes.NewReader(amalgamation), int64(len(amalgamation)))
	if err != nil {
		log.Fatal(err)
	}

	// Create Source Zip Reader
	rSource, err := zip.NewReader(bytes.NewReader(source), int64(len(source)))
	if err != nil {
		log.Fatal(err)
	}

	// Prepare vec1 before replacing any file, so a source that cannot be
	// used leaves the tree unchanged.
	vec1, err := buildVec1(rSource)
	if err != nil {
		log.Fatal(err)
	}

	// Extract Amalgamation
	for _, zf := range rAmalgamation.File {
		var f *os.File
		switch path.Base(zf.Name) {
		case "sqlite3.c":
			f, err = os.Create(filepath.Join(basedir, "sqlite3-binding.c"))
		case "sqlite3.h":
			f, err = os.Create(filepath.Join(basedir, "sqlite3-binding.h"))
		case "sqlite3ext.h":
			f, err = os.Create(filepath.Join(basedir, "sqlite3ext.h"))
		default:
			continue
		}
		if err != nil {
			log.Fatal(err)
		}
		zr, err := zf.Open()
		if err != nil {
			log.Fatal(err)
		}

		_, err = io.WriteString(f, "#ifndef USE_LIBSQLITE3\n")
		if err != nil {
			zr.Close()
			f.Close()
			log.Fatal(err)
		}
		if strings.HasSuffix(zf.Name, ".c") {
			// SQLite's Windows mutex uses SRWLOCK, which <windows.h> only
			// declares for Vista or later. Some toolchains (e.g. older 32-bit
			// MinGW) still default to an older target, so raise it when needed.
			_, err = io.WriteString(f, "#if defined(_WIN32) && (!defined(_WIN32_WINNT) || _WIN32_WINNT < 0x0600)\n#undef _WIN32_WINNT\n#define _WIN32_WINNT 0x0600\n#endif\n")
			if err != nil {
				zr.Close()
				f.Close()
				log.Fatal(err)
			}
		}
		scanner := bufio.NewScanner(zr)
		var werr error
		for scanner.Scan() {
			text := scanner.Text()
			if text == `#include "sqlite3.h"` {
				text = `#include "sqlite3-binding.h"
#ifdef __clang__
#define assert(condition) ((void)0)
#endif
`
			}
			_, werr = fmt.Fprintln(f, text)
			if werr != nil {
				break
			}
		}
		// A write failure must not be masked by scanner.Err(), which
		// reports nil in that case; either way a truncated output file
		// must never be reported as successfully extracted.
		if werr != nil {
			zr.Close()
			f.Close()
			log.Fatal(werr)
		}
		err = scanner.Err()
		if err != nil {
			zr.Close()
			f.Close()
			log.Fatal(err)
		}
		_, err = io.WriteString(f, "#else // USE_LIBSQLITE3\n // If users really want to link against the system sqlite3 we\n// need to make this file a noop.\n #endif")
		if err != nil {
			zr.Close()
			f.Close()
			log.Fatal(err)
		}
		zr.Close()
		if err := f.Close(); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Extracted: %v\n", filepath.Base(f.Name()))
	}

	// Write the vec1 extension, which is not part of the amalgamation.
	vec1Path := filepath.Join(basedir, "sqlite3-vec1.h")
	if err := os.WriteFile(vec1Path, vec1, 0644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Extracted: %v\n", filepath.Base(vec1Path))

	//Extract Source
	//for _, zf := range rSource.File {
	//	var f *os.File
	//	switch path.Base(zf.Name) {
	//	case "userauth.c":
	//		f, err = os.Create("../userauth.c")
	//	case "sqlite3userauth.h":
	//		f, err = os.Create("../userauth.h")
	//	default:
	//		continue
	//	}
	//	if err != nil {
	//		log.Fatal(err)
	//	}
	//	zr, err := zf.Open()
	//	if err != nil {
	//		log.Fatal(err)
	//	}

	//	_, err = io.Copy(f, zr)
	//	if err != nil {
	//		log.Fatal(err)
	//	}

	//	zr.Close()
	//	f.Close()
	//	fmt.Printf("extracted %v\n", filepath.Base(f.Name()))
	//}

	// Merge SQLite User Authentication into amalgamation
	//if err := mergeFile("../userauth.c", "../sqlite3-binding.c"); err != nil {
	//	log.Fatal(err)
	//}
	//if err := mergeFile("../userauth.h", "../sqlite3-binding.h"); err != nil {
	//	log.Fatal(err)
	//}

	os.Exit(0)
}
