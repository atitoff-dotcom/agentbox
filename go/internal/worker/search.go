package worker

import (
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

func isBinaryBytes(data []byte) bool {
	limit := len(data)
	if limit > 8192 {
		limit = 8192
	}
	return bytes.IndexByte(data[:limit], 0) != -1
}

// CmdGrep performs fast parallel text/regex search across directory or single file.
func CmdGrep(out, errOut io.Writer, query, rootPath string, maxResults int, fixed, filesOnly bool) int {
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

	var rx *regexp.Regexp
	if fixed {
		rx = regexp.MustCompile("(?i)" + regexp.QuoteMeta(query))
	} else {
		var compErr error
		rx, compErr = regexp.Compile("(?i)" + query)
		if compErr != nil {
			rx = regexp.MustCompile("(?i)" + regexp.QuoteMeta(query))
		}
	}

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
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".bak") {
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

				raw, err := os.ReadFile(fp)
				if err != nil || len(raw) == 0 || isBinaryBytes(raw) {
					continue
				}
				rel := filepath.Base(fp)
				if st.IsDir() {
					if r, err := filepath.Rel(cleanRoot, fp); err == nil {
						rel = filepath.ToSlash(r)
					}
				}

				lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
				for idx, line := range lines {
					if rx.MatchString(line) {
						mu.Lock()
						if done {
							mu.Unlock()
							return
						}
						if filesOnly {
							if !seenFiles[rel] {
								seenFiles[rel] = true
								matches = append(matches, grepMatch{relPath: rel})
								if len(matches) >= maxResults {
									done = true
									mu.Unlock()
									return
								}
							}
							mu.Unlock()
							break
						}
						matches = append(matches, grepMatch{
							relPath: rel,
							lineNo:  idx + 1,
							text:    strings.TrimSpace(line),
						})
						if len(matches) >= maxResults {
							done = true
							mu.Unlock()
							return
						}
						mu.Unlock()
					}
				}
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
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(cleanRoot, p)
		relSlash := filepath.ToSlash(rel)
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		for idx, line := range lines {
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
					hits = append(hits, grepMatch{relPath: relSlash, lineNo: idx + 1, text: sig})
					if len(hits) >= maxResults {
						return filepath.SkipAll
					}
				}
			}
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
