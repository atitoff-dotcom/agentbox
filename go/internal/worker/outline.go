package worker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type outlineItem struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Sig   string `json:"sig"`
	Name  string `json:"name"`
}

func outlinePythonViaExternal(filePath, content string) ([]outlineItem, bool) {
	pyBin := "python3"
	if _, err := exec.LookPath(pyBin); err != nil {
		pyBin = "python"
		if _, err := exec.LookPath(pyBin); err != nil {
			return nil, false
		}
	}
	pyScript := `import ast, json, sys
src = sys.stdin.read()
tree = ast.parse(src)
items = []
for node in tree.body:
    if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
        args = [a.arg for a in node.args.args]
        ret = f" -> {ast.unparse(node.returns)}" if getattr(node, "returns", None) else ""
        pref = "async def" if isinstance(node, ast.AsyncFunctionDef) else "def"
        items.append({"start": node.lineno, "end": getattr(node, "end_lineno", node.lineno), "name": node.name, "sig": f"{pref} {node.name}({', '.join(args)}){ret}"})
    elif isinstance(node, ast.ClassDef):
        bases = [ast.unparse(b) for b in node.bases]
        bstr = f"({', '.join(bases)})" if bases else ""
        items.append({"start": node.lineno, "end": getattr(node, "end_lineno", node.lineno), "name": node.name, "sig": f"class {node.name}{bstr}:"})
        for sub in node.body:
            if isinstance(sub, (ast.FunctionDef, ast.AsyncFunctionDef)):
                args = [a.arg for a in sub.args.args]
                ret = f" -> {ast.unparse(sub.returns)}" if getattr(sub, "returns", None) else ""
                pref = "async def" if isinstance(sub, ast.AsyncFunctionDef) else "def"
                items.append({"start": sub.lineno, "end": getattr(sub, "end_lineno", sub.lineno), "name": f"{node.name}.{sub.name}", "sig": f"    {pref} {sub.name}({', '.join(args)}){ret}"})
print(json.dumps(items))
`
	cmd := exec.Command(pyBin, "-c", pyScript)
	cmd.Stdin = strings.NewReader(content)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, false
	}
	var items []outlineItem
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil {
		return nil, false
	}
	return items, true
}

func goTypeBaseName(expr ast.Expr) (string, string) {
	switch t := expr.(type) {
	case *ast.StarExpr:
		base, disp := goTypeBaseName(t.X)
		return base, "*" + disp
	case *ast.Ident:
		return t.Name, t.Name
	case *ast.IndexExpr:
		base, disp := goTypeBaseName(t.X)
		return base, disp + "[...]"
	case *ast.IndexListExpr:
		base, disp := goTypeBaseName(t.X)
		return base, disp + "[...]"
	}
	return "", ""
}

func outlineGoNative(filePath, content string) ([]outlineItem, bool) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, content, 0)
	if err != nil {
		return nil, false
	}
	var items []outlineItem
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			start := fset.Position(d.Pos()).Line
			end := fset.Position(d.End()).Line
			recv := ""
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				base, disp := goTypeBaseName(d.Recv.List[0].Type)
				if base != "" {
					recv = "(" + disp + ") "
					name = base + "." + d.Name.Name
				}
			}
			sig := fmt.Sprintf("func %s%s(...)", recv, d.Name.Name)
			items = append(items, outlineItem{Start: start, End: end, Name: name, Sig: sig})
		case *ast.GenDecl:
			if d.Tok == token.TYPE {
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						start := fset.Position(ts.Pos()).Line
						end := fset.Position(ts.End()).Line
						kind := ""
						switch ts.Type.(type) {
						case *ast.StructType:
							kind = " struct"
						case *ast.InterfaceType:
							kind = " interface"
						}
						items = append(items, outlineItem{
							Start: start,
							End:   end,
							Name:  ts.Name.Name,
							Sig:   "type " + ts.Name.Name + kind,
						})
						if iface, ok := ts.Type.(*ast.InterfaceType); ok && iface.Methods != nil {
							for _, m := range iface.Methods.List {
								if len(m.Names) > 0 {
									mStart := fset.Position(m.Pos()).Line
									mEnd := fset.Position(m.End()).Line
									mName := m.Names[0].Name
									items = append(items, outlineItem{
										Start: mStart,
										End:   mEnd,
										Name:  ts.Name.Name + "." + mName,
										Sig:   fmt.Sprintf("  %s.%s(...)", ts.Name.Name, mName),
									})
								}
							}
						}
					}
				}
			}
		}
	}
	return items, true
}

var (
	rsImplRx   = regexp.MustCompile(`^\s*(?:unsafe\s+)?impl(?:<[^>]*>)?\s+(?:[a-zA-Z0-9_:]+\s+for\s+)?([a-zA-Z0-9_]+)`)
	rsItemRx   = regexp.MustCompile(`^\s*(?:pub(?:\([^)]+\))?\s+)?(?:async\s+|unsafe\s+|const\s+|extern\s+(?:"[^"]+"\s+)?)*(fn|struct|enum|trait|type|mod)\s+([a-zA-Z0-9_]+)`)
	rsMacroRx  = regexp.MustCompile(`^\s*macro_rules!\s+([a-zA-Z0-9_]+)`)
)

func outlineRust(content string) []outlineItem {
	lines := splitLines(content)
	var items []outlineItem
	type implCtx struct {
		target  string
		endLine int
	}
	var implStack []implCtx

	for idx, line := range lines {
		lineNum := idx + 1
		for len(implStack) > 0 && lineNum > implStack[len(implStack)-1].endLine {
			implStack = implStack[:len(implStack)-1]
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#[") {
			continue
		}
		if m := rsImplRx.FindStringSubmatch(line); len(m) > 1 {
			endLn := findBraceBlockEnd(lines, lineNum)
			sig := strings.TrimSpace(strings.TrimSuffix(trimmed, "{"))
			if len([]rune(sig)) > 100 {
				sig = string([]rune(sig)[:100])
			}
			items = append(items, outlineItem{Start: lineNum, End: endLn, Name: m[1], Sig: sig})
			implStack = append(implStack, implCtx{target: m[1], endLine: endLn})
			continue
		}
		if m := rsMacroRx.FindStringSubmatch(line); len(m) > 1 {
			endLn := findBraceBlockEnd(lines, lineNum)
			items = append(items, outlineItem{Start: lineNum, End: endLn, Name: m[1], Sig: "macro_rules! " + m[1]})
			continue
		}
		if m := rsItemRx.FindStringSubmatch(line); len(m) > 2 {
			kind, sym := m[1], m[2]
			endLn := lineNum
			if strings.Contains(line, "{") || kind == "fn" || kind == "struct" || kind == "enum" || kind == "trait" || kind == "mod" {
				if kind != "type" && !strings.HasSuffix(trimmed, ";") {
					endLn = findBraceBlockEnd(lines, lineNum)
				}
			}
			sig := strings.TrimSpace(strings.TrimSuffix(trimmed, "{"))
			if len([]rune(sig)) > 100 {
				sig = string([]rune(sig)[:100])
			}
			fullName := sym
			if len(implStack) > 0 && (kind == "fn" || kind == "type") {
				owner := implStack[len(implStack)-1].target
				fullName = owner + "::" + sym
				sig = fmt.Sprintf("  [%s] %s", fullName, sig)
			}
			items = append(items, outlineItem{Start: lineNum, End: endLn, Name: fullName, Sig: sig})
		}
	}
	return items
}

func findBraceBlockEnd(lines []string, startLine int) int {
	depth := 0
	foundOpen := false
	for i := startLine - 1; i < len(lines); i++ {
		for _, ch := range lines[i] {
			if ch == '{' {
				depth++
				foundOpen = true
			} else if ch == '}' {
				depth--
				if foundOpen && depth <= 0 {
					return i + 1
				}
			}
		}
	}
	return startLine
}

func findIndentBlockEnd(lines []string, startLine int) int {
	if startLine < 1 || startLine > len(lines) {
		return startLine
	}
	defLine := lines[startLine-1]
	baseIndent := len(defLine) - len(strings.TrimLeft(defLine, " \t"))
	endLine := startLine
	for i := startLine; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		curIndent := len(lines[i]) - len(strings.TrimLeft(lines[i], " \t"))
		if curIndent <= baseIndent {
			break
		}
		endLine = i + 1
	}
	return endLine
}

var braceOutlineRxs = []*regexp.Regexp{
	regexp.MustCompile(`^\s*(?:pub(?:\([^)]+\))?\s+)?(?:async\s+)?fn\s+([a-zA-Z0-9_]+)`),
	regexp.MustCompile(`^\s*(?:pub(?:\([^)]+\))?\s+)?(?:struct|enum|trait|impl)\s+([a-zA-Z0-9_]+)`),
	regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s+([a-zA-Z0-9_]+)`),
	regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:abstract\s+)?(?:class|interface|type)\s+([a-zA-Z0-9_]+)`),
	regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+([a-zA-Z0-9_]+)\s*=\s*(?:async\s*)?\([^)]*\)\s*=>`),
	regexp.MustCompile(`^\s*func\s+(?:\([^)]+\)\s*)?([a-zA-Z0-9_]+)\s*\(`),
}

var pyFallbackRx = regexp.MustCompile(`^\s*(?:async\s+)?(?:def|class)\s+([a-zA-Z0-9_]+)`)

func extractOutlineItems(filePath, content string) []outlineItem {
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext == ".py" {
		if items, ok := outlinePythonViaExternal(filePath, content); ok {
			return items
		}
		lines := splitLines(content)
		var items []outlineItem
		for idx, line := range lines {
			if m := pyFallbackRx.FindStringSubmatch(line); len(m) > 1 {
				endLn := findIndentBlockEnd(lines, idx+1)
				sig := strings.TrimSpace(line)
				items = append(items, outlineItem{Start: idx + 1, End: endLn, Name: m[1], Sig: sig})
			}
		}
		return items
	}
	if ext == ".go" {
		if items, ok := outlineGoNative(filePath, content); ok {
			return items
		}
	}
	if ext == ".rs" {
		return outlineRust(content)
	}

	lines := splitLines(content)
	var items []outlineItem
	for idx, line := range lines {
		for _, rx := range braceOutlineRxs {
			if m := rx.FindStringSubmatch(line); len(m) > 1 {
				endLn := findBraceBlockEnd(lines, idx+1)
				sig := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), "{"))
				if len([]rune(sig)) > 100 {
					sig = string([]rune(sig)[:100])
				}
				items = append(items, outlineItem{Start: idx + 1, End: endLn, Name: m[1], Sig: sig})
				break
			}
		}
	}
	return items
}

// CmdOutline prints AST/symbol outline for files or directories.
func CmdOutline(out, errOut io.Writer, paths []string) int {
	if len(paths) == 0 {
		fmt.Fprintln(errOut, "ERROR: Missing path for outline")
		return 1
	}
	var targets []string
	for _, rawP := range paths {
		st, err := os.Stat(rawP)
		if err != nil {
			fmt.Fprintf(errOut, "ERROR: File not found: %s\n", rawP)
			return 1
		}
		if !st.IsDir() {
			targets = append(targets, rawP)
		} else {
			_ = filepath.WalkDir(rawP, func(p string, d fs.DirEntry, err error) error {
				if err != nil || len(targets) >= 25 {
					return nil
				}
				if d.IsDir() {
					if p != rawP && (defaultIgnoredDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
						return filepath.SkipDir
					}
					return nil
				}
				if codeExts[strings.ToLower(filepath.Ext(d.Name()))] {
					targets = append(targets, p)
				}
				return nil
			})
		}
	}
	sort.Strings(targets)

	for idx, t := range targets {
		if idx > 0 {
			fmt.Fprintln(out)
		}
		raw, err := os.ReadFile(t)
		if err != nil {
			fmt.Fprintf(errOut, "ERROR: Failed to read %s: %v\n", t, err)
			continue
		}
		content := string(raw)
		lines := splitLines(content)
		fmt.Fprintf(out, "=== OUTLINE: %s (%d lines) ===\n", filepath.Base(t), len(lines))
		items := extractOutlineItems(t, content)
		for _, it := range items {
			if it.End > it.Start {
				fmt.Fprintf(out, "%4d-%4d | %s\n", it.Start, it.End, it.Sig)
			} else {
				fmt.Fprintf(out, "%4d      | %s\n", it.Start, it.Sig)
			}
		}
	}
	return 0
}

// CmdGetFn extracts exact function or Class.method slice from a file.
func CmdGetFn(out, errOut io.Writer, filePath, name string) int {
	st, err := os.Stat(filePath)
	if err != nil || st.IsDir() {
		fmt.Fprintf(errOut, "ERROR: File not found: %s\n", filePath)
		return 1
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to read %s: %v\n", filePath, err)
		return 1
	}
	content := string(raw)
	lines := splitLines(content)
	items := extractOutlineItems(filePath, content)

	var matched *outlineItem
	normQuery := strings.ReplaceAll(name, "::", ".")
	for i := range items {
		normItem := strings.ReplaceAll(items[i].Name, "::", ".")
		if items[i].Name == name || normItem == normQuery || strings.HasSuffix(normItem, "."+normQuery) {
			matched = &items[i]
			break
		}
	}
	if matched == nil {
		fmt.Fprintf(errOut, "ERROR: Symbol '%s' not found in %s\n", name, filepath.Base(filePath))
		return 1
	}
	fmt.Fprintf(out, "[%s: %s lines %d-%d]\n", filepath.Base(filePath), name, matched.Start, matched.End)
	for i := matched.Start; i <= matched.End && i <= len(lines); i++ {
		line := strings.TrimRight(lines[i-1], " \t\r")
		fmt.Fprintf(out, "%4d | %s\n", i, line)
	}
	return 0
}
