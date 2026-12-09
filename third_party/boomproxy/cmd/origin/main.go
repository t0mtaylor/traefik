// Command origin is the plain HTTP test origin the proxy images put behind
// HAProxy and Squid. It serves a directory of REAL fixtures (pact/fixtures/*.json,
// the BOOM test page, real top-100 CSS/JS) with correct Content-Types and NO
// compression of any kind — every BOOM byte in an end-to-end test therefore
// comes from the proxy under test, never from the origin.
//
// It lives in the shared proxy module so both images run the same origin and a
// difference between the two images can only come from the proxy itself.
package main

import (
	"flag"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	addr := flag.String("listen", ":8080", "listen address")
	root := flag.String("root", "/www", "document root")
	// -chunked serves every file WITHOUT a Content-Length, so the response goes
	// out chunked. That is not a curiosity: it is the shape a proxied API
	// response actually has, and a server that decides buffered-vs-streaming
	// from the response Content-Length never sees the size at header time. The
	// nginx module mis-routed every JSON body of that shape to Binary Object
	// until 2026-10-08 (see docs/plans/HTTP-COMPRESSION-FIXES-2026-10-08.md),
	// and no fixture served with a Content-Length can reproduce it.
	chunked := flag.Bool("chunked", false, "serve without Content-Length (chunked transfer)")
	flag.Parse()

	// Go's built-in table has no entry for .boom and gets .json right, but be
	// explicit: the strategy dispatch in every proxy keys off Content-Type.
	for ext, ct := range map[string]string{
		".json": "application/json",
		".boom": "application/x-boom",
		".css":  "text/css; charset=utf-8",
		".js":   "text/javascript; charset=utf-8",
		".html": "text/html; charset=utf-8",
		".xml":  "application/xml",
		".txt":  "text/plain; charset=utf-8",
	} {
		if err := mime.AddExtensionType(ext, ct); err != nil {
			log.Fatalf("mime %s: %v", ext, err)
		}
	}

	if _, err := os.Stat(*root); err != nil {
		log.Fatalf("document root %s: %v", *root, err)
	}

	files := http.FileServer(http.Dir(*root))
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("OK")) //nolint:errcheck
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// The origin never negotiates content coding: it must not be the thing
		// that produced a Content-Encoding the test then credits to the proxy.
		w.Header().Set("X-Origin", "boom-test-origin")
		if ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(r.URL.Path))); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if *chunked {
			serveChunked(w, r, *root)
			return
		}
		files.ServeHTTP(w, r)
	})

	log.Printf("boom-test-origin serving %s on %s (chunked=%v)", *root, *addr, *chunked)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

// serveChunked writes the file with NO Content-Length and in pieces, so the
// response is chunked. http.FileServer cannot do this: it always stats the file
// and sets Content-Length, which is exactly the header the buggy path had.
//
// Deliberately NOT a general file server - it only joins the cleaned request
// path to root and refuses anything that escapes it.
func serveChunked(w http.ResponseWriter, r *http.Request, root string) {
	name := filepath.Join(root, filepath.Clean("/"+r.URL.Path))
	rel, err := filepath.Rel(root, name)
	if err != nil || strings.HasPrefix(rel, "..") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	f, err := os.Open(name)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer f.Close() //nolint:errcheck
	if st, err := f.Stat(); err != nil || st.IsDir() {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// Set Content-Type by extension, like the non-chunked FileServer path and
	// every real chunked API — a downstream compressor keys its filter on it.
	// WriteHeader is explicit here, so net/http never sniffs one in for us.
	if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("X-Origin-Transfer", "chunked")
	w.WriteHeader(http.StatusOK)
	// 8 KB pieces with a flush each, so the body really arrives in chunks
	// rather than being coalesced into one write with a Content-Length.
	buf := make([]byte, 8192)
	flusher, _ := w.(http.Flusher)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			return
		}
	}
}
