package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

type ManifestEntry struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime"`
}

func parseGitignorePatterns(rootDir string) []string {
	raw, err := os.ReadFile(filepath.Join(rootDir, ".gitignore"))
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range splitLines(string(raw)) {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "!") {
			continue
		}
		out = append(out, s)
	}
	return out
}

func shouldIgnoreSyncRel(relSlash string, isDir bool, patterns []string) bool {
	parts := strings.Split(relSlash, "/")
	for _, p := range parts {
		if defaultIgnoredDirs[p] {
			return true
		}
		if strings.HasPrefix(p, ".") && p != ".gitignore" && p != ".env.example" {
			return true
		}
	}
	base := filepath.Base(relSlash)
	if strings.HasSuffix(base, ".pyc") || strings.HasSuffix(base, ".bak") || strings.HasSuffix(base, ".swp") {
		return true
	}
	for _, pat := range patterns {
		cp := strings.TrimPrefix(pat, "/")
		if strings.HasSuffix(cp, "/") {
			dp := strings.TrimSuffix(cp, "/")
			if relSlash == dp || base == dp || strings.HasPrefix(relSlash, dp+"/") {
				return true
			}
			continue
		}
		if m, _ := filepath.Match(cp, base); m {
			return true
		}
		if m, _ := filepath.Match(cp, relSlash); m {
			return true
		}
	}
	return false
}

func computeFileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func BuildSyncManifest(rootDir string) (map[string]ManifestEntry, error) {
	cleanRoot := resolveWorkDir(rootDir)
	patterns := parseGitignorePatterns(cleanRoot)

	type job struct {
		absPath  string
		relSlash string
		size     int64
		mtime    int64
	}
	var jobs []job

	err := filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == cleanRoot {
			return nil
		}
		rel, err := filepath.Rel(cleanRoot, p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if shouldIgnoreSyncRel(relSlash, d.IsDir(), patterns) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		jobs = append(jobs, job{
			absPath:  p,
			relSlash: relSlash,
			size:     info.Size(),
			mtime:    info.ModTime().Unix(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	ch := make(chan job, len(jobs))
	for _, j := range jobs {
		ch <- j
	}
	close(ch)

	var mu sync.Mutex
	res := make(map[string]ManifestEntry, len(jobs))
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				sum, err := computeFileSHA256(j.absPath)
				if err != nil {
					continue
				}
				mu.Lock()
				res[j.relSlash] = ManifestEntry{SHA256: sum, Size: j.size, MTime: j.mtime}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return res, nil
}

func PackSyncTarGz(rootDir string, relPaths []string, normalizeLF bool) ([]byte, error) {
	cleanRoot := resolveWorkDir(rootDir)
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	sort.Strings(relPaths)
	for _, rel := range relPaths {
		relClean := filepath.ToSlash(strings.TrimPrefix(rel, "/"))
		absP := filepath.Join(cleanRoot, filepath.FromSlash(relClean))
		raw, err := os.ReadFile(absP)
		if err != nil {
			continue
		}
		if normalizeLF && !isBinaryBytes(raw) {
			raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
		}
		hdr := &tar.Header{
			Name: relClean,
			Mode: 0644,
			Size: int64(len(raw)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(raw); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func UnpackSyncTarGz(rootDir string, tarGzBytes []byte) ([]string, error) {
	cleanRoot := resolveWorkDir(rootDir)
	gr, err := gzip.NewReader(bytes.NewReader(tarGzBytes))
	if err != nil {
		return nil, err
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	var extracted []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return extracted, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		dest := filepath.Join(cleanRoot, filepath.FromSlash(hdr.Name))
		if !strings.HasPrefix(dest, cleanRoot) {
			continue
		}
		_ = os.MkdirAll(filepath.Dir(dest), 0755)
		data, err := io.ReadAll(tr)
		if err != nil {
			return extracted, err
		}
		if err := os.WriteFile(dest, data, 0644); err != nil {
			return extracted, err
		}
		extracted = append(extracted, hdr.Name)
	}
	return extracted, nil
}

func CmdSyncManifest(out, errOut io.Writer, rootDir string) int {
	m, err := BuildSyncManifest(rootDir)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Manifest failed: %v\n", err)
		return 1
	}
	raw, _ := json.Marshal(m)
	fmt.Fprintln(out, string(raw))
	return 0
}

func CmdSyncPack(out, errOut io.Writer, rootDir string, relPaths []string, normalizeLF bool) int {
	data, err := PackSyncTarGz(rootDir, relPaths, normalizeLF)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Pack failed: %v\n", err)
		return 1
	}
	fmt.Fprintln(out, base64.StdEncoding.EncodeToString(data))
	return 0
}

func CmdSyncUnpack(out, errOut io.Writer, rootDir, tarB64 string, deletePaths []string) int {
	if tarB64 != "" {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(tarB64))
		if err != nil {
			fmt.Fprintf(errOut, "ERROR: Base64 decode failed: %v\n", err)
			return 1
		}
		if _, err := UnpackSyncTarGz(rootDir, raw); err != nil {
			fmt.Fprintf(errOut, "ERROR: Unpack failed: %v\n", err)
			return 1
		}
	}
	cleanRoot := resolveWorkDir(rootDir)
	for _, delRel := range deletePaths {
		dest := filepath.Join(cleanRoot, filepath.FromSlash(delRel))
		if strings.HasPrefix(dest, cleanRoot) {
			_ = os.Remove(dest)
		}
	}
	fmt.Fprintln(out, "OK")
	return 0
}

func CmdFileReadB64(out, errOut io.Writer, path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to read %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintln(out, base64.StdEncoding.EncodeToString(raw))
	return 0
}

func CmdFileWriteB64(out, errOut io.Writer, path, dataB64 string) int {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(dataB64))
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Invalid base64: %v\n", err)
		return 1
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	if err := os.WriteFile(path, raw, 0644); err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to write %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintln(out, "OK")
	return 0
}
