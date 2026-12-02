package worker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

var defaultIgnoredDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "__pycache__": true,
	"node_modules": true, ".venv": true, "venv": true, ".env": true,
	".tox": true, ".pytest_cache": true, ".mypy_cache": true,
	"dist": true, "build": true, ".next": true, ".svelte-kit": true,
	".agentbox": true, "target": true, "graphify-out": true,
}

func findGitRoot(p string) string {
	curr := p
	if st, err := os.Stat(curr); err == nil && !st.IsDir() {
		curr = filepath.Dir(curr)
	}
	for {
		if _, err := os.Stat(filepath.Join(curr, ".git")); err == nil {
			return curr
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			break
		}
		curr = parent
	}
	return ""
}

func getBackupPath(targetFile string) string {
	resolved, err := filepath.Abs(targetFile)
	if err != nil {
		resolved = targetFile
	}
	gitRoot := findGitRoot(resolved)
	var backupDir, bakName string
	if gitRoot != "" {
		backupDir = filepath.Join(gitRoot, ".agentbox", "backups")
		if rel, err := filepath.Rel(gitRoot, resolved); err == nil && !strings.HasPrefix(rel, "..") {
			bakName = strings.ReplaceAll(filepath.ToSlash(rel), "/", "__") + ".bak"
		} else {
			bakName = filepath.Base(resolved) + ".bak"
		}
	} else {
		home, _ := os.UserHomeDir()
		backupDir = filepath.Join(home, ".agentbox", "backups")
		h := fnv.New64a()
		_, _ = h.Write([]byte(resolved))
		bakName = fmt.Sprintf("%d_%s.bak", h.Sum64(), filepath.Base(resolved))
	}

	_ = os.MkdirAll(backupDir, 0755)
	if gitRoot != "" {
		gi := filepath.Join(gitRoot, ".agentbox", ".gitignore")
		if _, err := os.Stat(gi); os.IsNotExist(err) {
			_ = os.WriteFile(gi, []byte("*\n"), 0644)
		}
	}
	return filepath.Join(backupDir, bakName)
}

func checkPythonSyntax(code string) string {
	pyBin := "python3"
	if _, err := exec.LookPath(pyBin); err != nil {
		pyBin = "python"
		if _, err := exec.LookPath(pyBin); err != nil {
			return ""
		}
	}
	script := "import ast, sys\ntry:\n ast.parse(sys.stdin.read())\nexcept SyntaxError as e:\n line = (e.text or '').strip()\n msg = f'Line {e.lineno}: {e.msg}' + (f' -> `{line}`' if line else '')\n sys.stderr.write(msg)\n sys.exit(2)\n"
	cmd := exec.Command(pyBin, "-c", script)
	cmd.Stdin = strings.NewReader(code)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return msg
		}
	}
	return ""
}

func checkGoSyntax(content string) string {
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "patch.go", content, 0); err != nil {
		return err.Error()
	}
	return ""
}

func checkRustSyntax(content string) string {
	type bracePos struct {
		ch   rune
		line int
	}
	var stack []bracePos
	runes := []rune(content)
	n := len(runes)
	line := 1
	inLineComment := false
	blockCommentDepth := 0
	inString := false
	rawHashes := -1

	for i := 0; i < n; i++ {
		c := runes[i]
		if c == '\n' {
			line++
			inLineComment = false
			continue
		}
		if inLineComment {
			continue
		}
		if blockCommentDepth > 0 {
			if c == '/' && i+1 < n && runes[i+1] == '*' {
				blockCommentDepth++
				i++
			} else if c == '*' && i+1 < n && runes[i+1] == '/' {
				blockCommentDepth--
				i++
			}
			continue
		}
		if rawHashes >= 0 {
			if c == '"' {
				matched := true
				for h := 0; h < rawHashes; h++ {
					if i+1+h >= n || runes[i+1+h] != '#' {
						matched = false
						break
					}
				}
				if matched {
					i += rawHashes
					rawHashes = -1
				}
			}
			continue
		}
		if inString {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		if c == '/' && i+1 < n {
			if runes[i+1] == '/' {
				inLineComment = true
				i++
				continue
			}
			if runes[i+1] == '*' {
				blockCommentDepth = 1
				i++
				continue
			}
		}
		if (c == 'r' || c == 'b') && i+1 < n {
			j := i + 1
			if c == 'b' && runes[j] == 'r' {
				j++
			}
			if c == 'r' || j > i+1 {
				hashes := 0
				for j < n && runes[j] == '#' {
					hashes++
					j++
				}
				if j < n && runes[j] == '"' {
					rawHashes = hashes
					i = j
					continue
				}
			}
		}
		if c == '"' {
			inString = true
			continue
		}
		if c == '\'' {
			if i+2 < n && runes[i+1] == '\\' {
				endIdx := i + 3
				for endIdx < n && endIdx <= i+10 && runes[endIdx] != '\'' && runes[endIdx] != '\n' {
					endIdx++
				}
				if endIdx < n && runes[endIdx] == '\'' {
					i = endIdx
					continue
				}
			} else if i+2 < n && runes[i+2] == '\'' {
				i += 2
				continue
			}
			continue
		}
		switch c {
		case '(', '[', '{':
			stack = append(stack, bracePos{ch: c, line: line})
		case ')', ']', '}':
			if len(stack) == 0 {
				return fmt.Sprintf("unmatched '%c' at line %d", c, line)
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if (c == ')' && top.ch != '(') || (c == ']' && top.ch != '[') || (c == '}' && top.ch != '{') {
				return fmt.Sprintf("mismatched '%c' at line %d (opened '%c' at line %d)", c, line, top.ch, top.line)
			}
		}
	}
	if blockCommentDepth > 0 {
		return "unterminated block comment /*"
	}
	if inString || rawHashes >= 0 {
		return "unterminated string literal"
	}
	if len(stack) > 0 {
		top := stack[len(stack)-1]
		return fmt.Sprintf("unclosed '%c' opened at line %d", top.ch, top.line)
	}
	return ""
}

func validateSyntax(path, oldContent, newContent string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".py":
		if oldContent != "" && checkPythonSyntax(oldContent) != "" {
			return ""
		}
		return checkPythonSyntax(newContent)
	case ".go":
		if oldContent != "" && checkGoSyntax(oldContent) != "" {
			return ""
		}
		return checkGoSyntax(newContent)
	case ".rs":
		if oldContent != "" && checkRustSyntax(oldContent) != "" {
			return ""
		}
		return checkRustSyntax(newContent)
	case ".json":
		if oldContent != "" {
			var tmp interface{}
			if json.Unmarshal([]byte(oldContent), &tmp) != nil {
				return ""
			}
		}
		var tmp interface{}
		if err := json.Unmarshal([]byte(newContent), &tmp); err != nil {
			return err.Error()
		}
	}
	return ""
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return []string{}
	}
	return strings.Split(s, "\n")
}

func CmdView(out, errOut io.Writer, path string, start, end, tail int) int {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		fmt.Fprintf(errOut, "ERROR: File not found: %s\n", path)
		return 1
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to read %s: %v\n", path, err)
		return 1
	}
	lines := splitLines(string(raw))
	total := len(lines)
	s, e := 1, total
	if tail > 0 {
		s = total - tail + 1
		if s < 1 {
			s = 1
		}
		e = total
	} else if start < 0 {
		s = total + start + 1
		if s < 1 {
			s = 1
		}
		if end < 0 {
			e = total + end + 1
			if e > total {
				e = total
			}
			if e < s {
				e = s
			}
		} else {
			e = total
		}
	} else {
		if start > 1 {
			s = start
		}
		if end > 0 && end < total {
			e = end
		}
	}

	fmt.Fprintf(out, "[%s: lines %d-%d of %d]\n", filepath.Base(path), s, e, total)
	for i := s; i <= e && i <= total; i++ {
		line := strings.TrimRight(lines[i-1], " \t\r")
		fmt.Fprintf(out, "%4d | %s\n", i, line)
	}
	return 0
}

func CmdTree(out, errOut io.Writer, root string, maxDepth int) int {
	if _, err := os.Stat(root); err != nil {
		fmt.Fprintf(errOut, "ERROR: Directory not found: %s\n", root)
		return 1
	}
	if maxDepth <= 0 {
		maxDepth = 2
	}
	fmt.Fprintf(out, "=== TREE: %s (depth <= %d) ===\n", root, maxDepth)
	cleanRoot := filepath.Clean(root)

	_ = filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(cleanRoot, p)
		level := 0
		if rel != "." {
			level = len(strings.Split(filepath.ToSlash(rel), "/"))
		}
		if d.IsDir() {
			if level > 0 && (defaultIgnoredDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			if level > maxDepth {
				return filepath.SkipDir
			}
			if level > 0 {
				fmt.Fprintf(out, "%s📂 %s/\n", strings.Repeat("  ", level), d.Name())
			}
			entries, err := os.ReadDir(p)
			if err != nil {
				return nil
			}
			var visible []string
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				name := ent.Name()
				if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, ".swp") {
					continue
				}
				visible = append(visible, name)
			}
			sort.Strings(visible)
			subIndent := strings.Repeat("  ", level+1)
			limit := len(visible)
			if limit > 15 {
				limit = 15
			}
			for _, f := range visible[:limit] {
				fmt.Fprintf(out, "%s📄 %s\n", subIndent, f)
			}
			if len(visible) > 15 {
				fmt.Fprintf(out, "%s... and %d more files\n", subIndent, len(visible)-15)
			}
		}
		return nil
	})
	return 0
}

func CmdWrite(out, errOut io.Writer, path, content string, appendMode, checkSyntax bool) int {
	var oldBytes []byte
	var oldNorm string
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		oldBytes, _ = os.ReadFile(path)
		oldNorm = strings.ReplaceAll(string(oldBytes), "\r\n", "\n")
	}

	newFull := content
	if appendMode && oldNorm != "" {
		newFull = oldNorm + content
	}
	if checkSyntax {
		if synErr := validateSyntax(path, oldNorm, strings.ReplaceAll(newFull, "\r\n", "\n")); synErr != "" {
			fmt.Fprintf(errOut, "ERROR: Write rejected — syntax error in %s (%s). File was NOT modified.\n", filepath.Base(path), synErr)
			return 1
		}
	}

	if len(oldBytes) > 0 {
		bakPath := getBackupPath(path)
		_ = os.WriteFile(bakPath, oldBytes, 0644)
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	if err := os.WriteFile(path, []byte(newFull), 0644); err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to write %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintln(out, "OK")
	return 0
}

func CmdPatch(out, errOut io.Writer, path, oldText, newText string, replaceAll, checkSyntax bool) int {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		fmt.Fprintf(errOut, "ERROR: File not found: %s\n", path)
		return 1
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to read %s: %v\n", path, err)
		return 1
	}
	fileNewline := "\n"
	if bytes.Contains(rawBytes, []byte("\r\n")) {
		fileNewline = "\r\n"
	}

	normContent := strings.ReplaceAll(string(rawBytes), "\r\n", "\n")
	normOld := strings.ReplaceAll(oldText, "\r\n", "\n")
	normNew := strings.ReplaceAll(newText, "\r\n", "\n")

	count := strings.Count(normContent, normOld)
	var newNormContent string
	matchedFuzzy := false

	if count == 0 {
		cLines := strings.Split(normContent, "\n")
		oLines := strings.Split(normOld, "\n")
		if len(oLines) > 0 {
			cStrip := make([]string, len(cLines))
			for i, l := range cLines {
				cStrip[i] = strings.TrimRight(l, " \t")
			}
			oStrip := make([]string, len(oLines))
			for i, l := range oLines {
				oStrip[i] = strings.TrimRight(l, " \t")
			}
			mLen := len(oStrip)
			var indices []int
			for i := 0; i <= len(cStrip)-mLen; i++ {
				match := true
				for j := 0; j < mLen; j++ {
					if cStrip[i+j] != oStrip[j] {
						match = false
						break
					}
				}
				if match {
					indices = append(indices, i)
				}
			}
			count = len(indices)
			if count == 1 || (count > 1 && replaceAll) {
				matchedFuzzy = true
				nLines := strings.Split(normNew, "\n")
				useIndices := indices
				if !replaceAll {
					useIndices = indices[:1]
				}
				for k := len(useIndices) - 1; k >= 0; k-- {
					idx := useIndices[k]
					updated := make([]string, 0, len(cLines)-mLen+len(nLines))
					updated = append(updated, cLines[:idx]...)
					updated = append(updated, nLines...)
					updated = append(updated, cLines[idx+mLen:]...)
					cLines = updated
				}
				newNormContent = strings.Join(cLines, "\n")
			}
		}
	}

	if count == 0 {
		fmt.Fprintf(errOut, "ERROR: Target content not found in %s\n", filepath.Base(path))
		return 1
	}
	if count > 1 && !replaceAll {
		fmt.Fprintf(errOut, "ERROR: Target content found %d times in %s. Provide unique context or use --all\n", count, filepath.Base(path))
		return 1
	}

	if !matchedFuzzy {
		if replaceAll {
			newNormContent = strings.ReplaceAll(normContent, normOld, normNew)
		} else {
			newNormContent = strings.Replace(normContent, normOld, normNew, 1)
		}
	}

	if checkSyntax {
		if synErr := validateSyntax(path, normContent, newNormContent); synErr != "" {
			kind := "SyntaxError"
			switch strings.ToLower(filepath.Ext(path)) {
			case ".py":
				kind = "Python SyntaxError"
			case ".go":
				kind = "Go SyntaxError"
			case ".rs":
				kind = "Rust SyntaxError"
			case ".json":
				kind = "JSON SyntaxError"
			}
			fmt.Fprintf(errOut, "ERROR: Patch rejected — introduced %s in %s (%s). File was NOT modified.\n", kind, filepath.Base(path), synErr)
			return 1
		}
	}

	bakPath := getBackupPath(path)
	if err := os.WriteFile(bakPath, rawBytes, 0644); err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to create backup %s: %v\n", filepath.Base(bakPath), err)
		return 1
	}

	finalContent := newNormContent
	if fileNewline == "\r\n" {
		finalContent = strings.ReplaceAll(newNormContent, "\n", "\r\n")
	}
	if err := os.WriteFile(path, []byte(finalContent), 0644); err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to write %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintln(out, "OK")
	return 0
}

func CmdPatchLines(out, errOut io.Writer, path string, start, end int, content string, checkSyntax bool) int {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		fmt.Fprintf(errOut, "ERROR: File not found: %s\n", path)
		return 1
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to read %s: %v\n", path, err)
		return 1
	}
	fileNewline := "\n"
	if bytes.Contains(rawBytes, []byte("\r\n")) {
		fileNewline = "\r\n"
	}
	normContent := strings.ReplaceAll(string(rawBytes), "\r\n", "\n")
	lines := strings.Split(normContent, "\n")
	total := len(lines)
	if start < 1 || end < start || end > total {
		fmt.Fprintf(errOut, "ERROR: Invalid line range %d..%d for %s (total %d lines)\n", start, end, filepath.Base(path), total)
		return 1
	}

	normInsert := strings.ReplaceAll(content, "\r\n", "\n")
	normInsert = strings.TrimSuffix(normInsert, "\n")
	insertLines := strings.Split(normInsert, "\n")

	updated := make([]string, 0, total-(end-start+1)+len(insertLines))
	updated = append(updated, lines[:start-1]...)
	updated = append(updated, insertLines...)
	updated = append(updated, lines[end:]...)
	newNormContent := strings.Join(updated, "\n")

	if checkSyntax {
		if synErr := validateSyntax(path, normContent, newNormContent); synErr != "" {
			fmt.Fprintf(errOut, "ERROR: Patch rejected — introduced SyntaxError in %s (%s). File was NOT modified.\n", filepath.Base(path), synErr)
			return 1
		}
	}

	bakPath := getBackupPath(path)
	_ = os.WriteFile(bakPath, rawBytes, 0644)

	finalContent := newNormContent
	if fileNewline == "\r\n" {
		finalContent = strings.ReplaceAll(newNormContent, "\n", "\r\n")
	}
	if err := os.WriteFile(path, []byte(finalContent), 0644); err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to write %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintln(out, "OK")
	return 0
}

func CmdRollback(out, errOut io.Writer, path string) int {
	bakPath := getBackupPath(path)
	bakBytes, err := os.ReadFile(bakPath)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: No backup found for %s\n", path)
		return 1
	}
	if err := os.WriteFile(path, bakBytes, 0644); err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to restore %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintf(out, "OK: Restored %s from backup\n", filepath.Base(path))
	return 0
}

func copyFileAndRemove(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}

func CmdRm(out, errOut io.Writer, paths []string, recursive bool) int {
	if len(paths) == 0 {
		fmt.Fprintln(errOut, "ERROR: No paths specified for rm")
		return 1
	}
	cwd, _ := os.Getwd()
	absCwd, _ := filepath.Abs(cwd)

	for _, p := range paths {
		clean := strings.TrimSpace(p)
		if clean == "" {
			continue
		}
		absP, err := filepath.Abs(clean)
		if err != nil {
			fmt.Fprintf(errOut, "ERROR: Invalid path %s: %v\n", clean, err)
			return 1
		}
		if absP == "/" || filepath.Dir(absP) == absP || (absCwd != "" && absP == absCwd) {
			fmt.Fprintf(errOut, "ERROR: Refusing to remove root or current working directory: %s\n", clean)
			return 1
		}
		st, err := os.Lstat(clean)
		if err != nil {
			fmt.Fprintf(errOut, "ERROR: Path not found: %s\n", clean)
			return 1
		}
		if st.IsDir() {
			if !recursive {
				fmt.Fprintf(errOut, "ERROR: Is a directory (use -r to remove): %s\n", clean)
				return 1
			}
			if err := os.RemoveAll(clean); err != nil {
				fmt.Fprintf(errOut, "ERROR: Failed to remove %s: %v\n", clean, err)
				return 1
			}
		} else {
			if err := os.Remove(clean); err != nil {
				fmt.Fprintf(errOut, "ERROR: Failed to remove %s: %v\n", clean, err)
				return 1
			}
		}
	}
	fmt.Fprintf(out, "OK: Removed %d item(s)\n", len(paths))
	return 0
}

func CmdMv(out, errOut io.Writer, src, dst string) int {
	src = strings.TrimSpace(src)
	dst = strings.TrimSpace(dst)
	if src == "" || dst == "" {
		fmt.Fprintln(errOut, "ERROR: Source and destination paths are required for mv")
		return 1
	}
	if _, err := os.Lstat(src); err != nil {
		fmt.Fprintf(errOut, "ERROR: Source not found: %s\n", src)
		return 1
	}
	finalDst := dst
	if st, err := os.Stat(dst); err == nil && st.IsDir() {
		finalDst = filepath.Join(dst, filepath.Base(src))
	} else {
		parent := filepath.Dir(finalDst)
		if parent != "" && parent != "." {
			if err := os.MkdirAll(parent, 0755); err != nil {
				fmt.Fprintf(errOut, "ERROR: Failed to create directory %s: %v\n", parent, err)
				return 1
			}
		}
	}
	if err := os.Rename(src, finalDst); err != nil {
		if st, sErr := os.Lstat(src); sErr == nil && !st.IsDir() {
			if cErr := copyFileAndRemove(src, finalDst); cErr == nil {
				fmt.Fprintf(out, "OK: Moved %s -> %s\n", src, finalDst)
				return 0
			}
		}
		fmt.Fprintf(errOut, "ERROR: Failed to move %s -> %s: %v\n", src, finalDst, err)
		return 1
	}
	fmt.Fprintf(out, "OK: Moved %s -> %s\n", src, finalDst)
	return 0
}
