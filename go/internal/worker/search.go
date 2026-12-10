package worker

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
)

type grepMatch struct {
	relPath string
	lineNo  int
	text    string
}

const (
	maxDirSearchFileSize = 2 << 20  // 2 MB limit when walking directories
	maxScanLineBytes     = 64 << 10 // 64 KB max line length to skip minified blobs
)

var binaryExts = map[string]bool{
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".bin": true, ".o": true, ".a": true, ".obj": true,
	".zip": true, ".tar": true, ".gz": true, ".tgz": true, ".bz2": true, ".xz": true, ".7z": true, ".rar": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".ico": true, ".bmp": true, ".tiff": true,
	".mp3": true, ".mp4": true, ".wav": true, ".avi": true, ".mov": true, ".mkv": true, ".flac": true, ".ogg": true,
	".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
	".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true,
	".sqlite": true, ".sqlite3": true, ".db": true, ".pyc": true, ".pyo": true, ".class": true, ".jar": true, ".wasm": true,
}

func isBinaryBytes(data []byte) bool {
	limit := len(data)
	if limit > 8192 {
		limit = 8192
	}
	return bytes.IndexByte(data[:limit], 0) != -1
}

// openTextFile checks extension, optional size limit, and first 8KB for NUL bytes before streaming.
func openTextFile(fp string, maxSize int64) (*os.File, error) {
	if binaryExts[strings.ToLower(filepath.Ext(fp))] {
		return nil, os.ErrInvalid
	}
	f, err := os.Open(fp)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.IsDir() || info.Size() == 0 {
		f.Close()
		return nil, os.ErrInvalid
	}
	if maxSize > 0 && info.Size() > maxSize {
		f.Close()
		return nil, os.ErrInvalid
	}
	var head [8192]byte
	n, err := f.Read(head[:])
	if err != nil && err != io.EOF {
		f.Close()
		return nil, err
	}
	if n == 0 || isBinaryBytes(head[:n]) {
		f.Close()
		return nil, os.ErrInvalid
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// scanFileLines streams lines from r, skipping overly long minified lines cleanly.
func scanFileLines(r io.Reader, fn func(lineNo int, line string) bool) {
	br := bufio.NewReaderSize(r, 32<<10)
	lineNo := 0
	var buf []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(chunk) > 0 || !isPrefix {
			if isPrefix {
				// Drain remainder of oversized line (> maxScanLineBytes) without allocating
				if len(buf)+len(chunk) <= maxScanLineBytes {
					buf = append(buf, chunk...)
				}
				for isPrefix && err == nil {
					_, isPrefix, err = br.ReadLine()
				}
				lineNo++
				if len(buf) > 0 {
					if !fn(lineNo, string(buf)) {
						return
					}
					buf = buf[:0]
				}
			} else if len(buf) > 0 {
				if len(buf)+len(chunk) <= maxScanLineBytes {
					buf = append(buf, chunk...)
				}
				lineNo++
				if !fn(lineNo, string(buf)) {
					return
				}
				buf = buf[:0]
			} else {
				lineNo++
				if !fn(lineNo, string(chunk)) {
					return
				}
			}
		}
		if err != nil {
			break
		}
	}
}

// CmdGrep performs fast parallel text/regex search across directory or single file.
func CmdGrep(out, errOut io.Writer, query, rootPath string, maxResults int, fixed, filesOnly bool, extraQueries ...string) int {
	if rootPath == "" {
		rootPath = "."
	}
	if maxResults <= 0 {
		maxResults = 20
	}
	st, err := os.Stat(rootPath)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Path not found: %s\n", rootPath)
		return 1
	}

	var queries []string
	if query != "" {
		queries = append(queries, query)
	}
	for _, eq := range extraQueries {
		if eq != "" {
			queries = append(queries, eq)
		}
	}
	if len(queries) == 0 {
		fmt.Fprintln(errOut, "ERROR: Empty search query")
		return 1
	}
	var parts []string
	for _, q := range queries {
		if fixed {
			parts = append(parts, regexp.QuoteMeta(q))
		} else if _, compErr := regexp.Compile(q); compErr != nil {
			parts = append(parts, regexp.QuoteMeta(q))
		} else {
			parts = append(parts, "(?:"+q+")")
		}
	}
	rx := regexp.MustCompile("(?i)(?:" + strings.Join(parts, "|") + ")")

	var files []string
	cleanRoot := filepath.Clean(rootPath)
	if !st.IsDir() {
		files = append(files, cleanRoot)
	} else {
		_ = filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != cleanRoot && (defaultIgnoredDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || binaryExts[strings.ToLower(filepath.Ext(name))] {
				return nil
			}
			files = append(files, p)
			return nil
		})
	}
	sort.Strings(files)

	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	fileCh := make(chan string, len(files))
	for _, f := range files {
		fileCh <- f
	}
	close(fileCh)

	var mu sync.Mutex
	var matches []grepMatch
	seenFiles := make(map[string]bool)
	done := false

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for fp := range fileCh {
				mu.Lock()
				if done {
					mu.Unlock()
					return
				}
				mu.Unlock()

				var sizeLimit int64
				if st.IsDir() {
					sizeLimit = maxDirSearchFileSize
				}
				f, err := openTextFile(fp, sizeLimit)
				if err != nil {
					continue
				}
				rel := filepath.Base(fp)
				if st.IsDir() {
					if r, err := filepath.Rel(cleanRoot, fp); err == nil {
						rel = filepath.ToSlash(r)
					}
				}

				scanFileLines(f, func(lineNo int, line string) bool {
					if !rx.MatchString(line) {
						return true
					}
					mu.Lock()
					defer mu.Unlock()
					if done {
						return false
					}
					if filesOnly {
						if !seenFiles[rel] {
							seenFiles[rel] = true
							matches = append(matches, grepMatch{relPath: rel})
							if len(matches) >= maxResults {
								done = true
							}
						}
						return false
					}
					matches = append(matches, grepMatch{
						relPath: rel,
						lineNo:  lineNo,
						text:    strings.TrimSpace(line),
					})
					if len(matches) >= maxResults {
						done = true
						return false
					}
					return true
				})
				f.Close()
			}
		}()
	}
	wg.Wait()

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].relPath != matches[j].relPath {
			return matches[i].relPath < matches[j].relPath
		}
		return matches[i].lineNo < matches[j].lineNo
	})
	if len(matches) > maxResults {
		matches = matches[:maxResults]
	}

	for _, m := range matches {
		if filesOnly {
			fmt.Fprintln(out, m.relPath)
		} else {
			snippet := m.text
			if len([]rune(snippet)) > 120 {
				snippet = string([]rune(snippet)[:120])
			}
			fmt.Fprintf(out, "%s:%d | %s\n", m.relPath, m.lineNo, snippet)
		}
	}
	if !filesOnly && len(matches) >= maxResults {
		fmt.Fprintf(out, "... [stopped at max %d results]\n", maxResults)
	}
	return 0
}

var codeExts = map[string]bool{
	".py": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true,
	".rs": true, ".go": true, ".c": true, ".cpp": true, ".h": true, ".hpp": true,
}

var symbolRx = regexp.MustCompile(`^\s*(?:pub\s+)?(?:async\s+)?(?:export\s+)?(?:default\s+)?(?:def|fn|function|class|struct|trait|func)\s+(?:\([^)]+\)\s*)?([a-zA-Z0-9_]+)`)

// CmdFindFn locates function/class definitions across the project.
func CmdFindFn(out, errOut io.Writer, name, rootPath string, exact bool, maxResults int) int {
	if rootPath == "" {
		rootPath = "."
	}
	if maxResults <= 0 {
		maxResults = 30
	}
	st, err := os.Stat(rootPath)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Directory not found: %s\n", rootPath)
		return 1
	}
	searchRoot := rootPath
	if !st.IsDir() {
		searchRoot = filepath.Dir(rootPath)
	}
	cleanRoot := filepath.Clean(searchRoot)
	targetLower := strings.ToLower(name)

	var hits []grepMatch
	_ = filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || len(hits) >= maxResults {
			return nil
		}
		if d.IsDir() {
			if p != cleanRoot && (defaultIgnoredDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !codeExts[strings.ToLower(filepath.Ext(d.Name()))] {
			return nil
		}
		f, err := openTextFile(p, maxDirSearchFileSize)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(cleanRoot, p)
		relSlash := filepath.ToSlash(rel)
		scanFileLines(f, func(lineNo int, line string) bool {
			m := symbolRx.FindStringSubmatch(line)
			if len(m) > 1 {
				sym := m[1]
				matched := (sym == name)
				if !exact {
					matched = strings.Contains(strings.ToLower(sym), targetLower)
				}
				if matched {
					sig := strings.TrimSpace(line)
					if len([]rune(sig)) > 90 {
						sig = string([]rune(sig)[:90])
					}
					hits = append(hits, grepMatch{relPath: relSlash, lineNo: lineNo, text: sig})
					if len(hits) >= maxResults {
						return false
					}
				}
			}
			return true
		})
		f.Close()
		if len(hits) >= maxResults {
			return filepath.SkipAll
		}
		return nil
	})

	if len(hits) == 0 {
		fmt.Fprintf(out, "No symbols found matching '%s' in %s\n", name, filepath.Base(cleanRoot))
		return 0
	}
	fmt.Fprintf(out, "=== FOUND SYMBOLS: '%s' (%d matches) ===\n", name, len(hits))
	for _, h := range hits {
		fmt.Fprintf(out, "  %s:%d | %s\n", h.relPath, h.lineNo, h.text)
	}
	return 0
}

// CmdRefs finds whole-word usages of a symbol across code files.
func CmdRefs(out, errOut io.Writer, sym, rootPath string, maxResults int) int {
	if maxResults <= 0 {
		maxResults = 40
	}
	return CmdGrep(out, errOut, `\b`+regexp.QuoteMeta(sym)+`\b`, rootPath, maxResults, false, false)
}
