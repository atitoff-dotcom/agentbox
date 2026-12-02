package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Target struct {
	Name           string `json:"name,omitempty"`
	Host           string `json:"host"`
	Cwd            string `json:"cwd"`
	Venv           string `json:"venv"`
	ReadOnly       bool   `json:"readonly"`
	ConnectTimeout int    `json:"connect_timeout,omitempty"`
}

type Config struct {
	Host           string            `json:"host"`
	Cwd            string            `json:"cwd"`
	Venv           string            `json:"venv"`
	Timeout        int               `json:"timeout"`
	ConnectTimeout int               `json:"connect_timeout"`
	Tail           int               `json:"tail"`
	Tasks          map[string]string `json:"tasks"`
	DefaultTarget  string            `json:"default_target"`
	Targets        map[string]Target `json:"targets"`
	ReadOnly       bool              `json:"readonly"`
}

func GlobalConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".agentbox"
	}
	return filepath.Join(home, ".agentbox")
}

func GlobalConfigFile() string {
	return filepath.Join(GlobalConfigDir(), "config.json")
}

// FindLocalConfig searches upwards from start directory to .git or filesystem root.
func FindLocalConfig(start string) string {
	if start == "" {
		var err error
		start, err = os.Getwd()
		if err != nil {
			return ""
		}
	}
	cur, err := filepath.Abs(start)
	if err != nil {
		cur = start
	}
	info, err := os.Stat(cur)
	if err == nil && !info.IsDir() {
		cur = filepath.Dir(cur)
	}

	for {
		candidate := filepath.Join(cur, ".agentbox.json")
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

func GetLocalConfigFile(start string) string {
	if found := FindLocalConfig(start); found != "" {
		return found
	}
	if start != "" {
		base := start
		if st, err := os.Stat(start); err == nil && !st.IsDir() {
			base = filepath.Dir(start)
		}
		return filepath.Join(base, ".agentbox.json")
	}
	return ".agentbox.json"
}

func parseRawConfig(path string) (map[string]interface{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func parseTargetMap(v map[string]interface{}) Target {
	t := Target{}
	if s, ok := v["host"].(string); ok {
		t.Host = s
	}
	if s, ok := v["cwd"].(string); ok {
		t.Cwd = s
	}
	if s, ok := v["venv"].(string); ok {
		t.Venv = s
	}
	if b, ok := v["readonly"].(bool); ok && b {
		t.ReadOnly = true
	}
	if b, ok := v["read_only"].(bool); ok && b {
		t.ReadOnly = true
	}
	if f, ok := v["connect_timeout"].(float64); ok && f > 0 {
		t.ConnectTimeout = int(f)
	}
	return t
}

func applyRawToConfig(cfg *Config, raw map[string]interface{}) {
	if s, ok := raw["host"].(string); ok {
		cfg.Host = s
	}
	if s, ok := raw["cwd"].(string); ok {
		cfg.Cwd = s
	}
	if s, ok := raw["venv"].(string); ok {
		cfg.Venv = s
	}
	if f, ok := raw["timeout"].(float64); ok && f > 0 {
		cfg.Timeout = int(f)
	}
	if f, ok := raw["connect_timeout"].(float64); ok && f > 0 {
		cfg.ConnectTimeout = int(f)
	}
	if f, ok := raw["tail"].(float64); ok && f > 0 {
		cfg.Tail = int(f)
	}
	if s, ok := raw["default_target"].(string); ok {
		cfg.DefaultTarget = s
	}
	if b, ok := raw["readonly"].(bool); ok {
		cfg.ReadOnly = b
	} else if b, ok := raw["read_only"].(bool); ok {
		cfg.ReadOnly = b
	}
	if tasksRaw, ok := raw["tasks"].(map[string]interface{}); ok {
		for k, v := range tasksRaw {
			if vs, ok := v.(string); ok {
				cfg.Tasks[k] = vs
			}
		}
	}
	if targetsRaw, ok := raw["targets"].(map[string]interface{}); ok {
		for k, v := range targetsRaw {
			if vm, ok := v.(map[string]interface{}); ok {
				t := parseTargetMap(vm)
				t.Name = k
				cfg.Targets[k] = t
			}
		}
	}
}

// LoadConfig loads merged configuration: default -> global -> local.
func LoadConfig(start string) *Config {
	cfg := &Config{
		Timeout:        300,
		ConnectTimeout: 5,
		Tail:           15,
		Tasks:          make(map[string]string),
		Targets:        make(map[string]Target),
	}

	if gRaw, err := parseRawConfig(GlobalConfigFile()); err == nil {
		applyRawToConfig(cfg, gRaw)
	}

	localPath := GetLocalConfigFile(start)
	if lRaw, err := parseRawConfig(localPath); err == nil {
		applyRawToConfig(cfg, lRaw)
	} else {
		// Zero-config Local First: without .agentbox.json, everything runs locally
		cfg.Host = ""
		cfg.Cwd = ""
	}
	return cfg
}

// ResolveTarget resolves explicit target name, default_target, local, or ad-hoc SSH host.
func ResolveTarget(target string, cfg *Config) Target {
	if cfg == nil {
		cfg = LoadConfig("")
	}

	tClean := strings.TrimSpace(target)
	if tClean != "" {
		if t, ok := cfg.Targets[tClean]; ok {
			t.Name = tClean
			if t.ConnectTimeout <= 0 {
				t.ConnectTimeout = cfg.ConnectTimeout
			}
			return t
		}
		if strings.EqualFold(tClean, "local") {
			return Target{Name: "local", ConnectTimeout: cfg.ConnectTimeout}
		}
		return Target{Name: tClean, Host: tClean, ConnectTimeout: cfg.ConnectTimeout}
	}

	if cfg.DefaultTarget != "" {
		if t, ok := cfg.Targets[cfg.DefaultTarget]; ok {
			t.Name = cfg.DefaultTarget
			if t.ConnectTimeout <= 0 {
				t.ConnectTimeout = cfg.ConnectTimeout
			}
			return t
		}
		if strings.EqualFold(cfg.DefaultTarget, "local") {
			return Target{Name: "local", ConnectTimeout: cfg.ConnectTimeout}
		}
	}

	name := cfg.Host
	if name == "" {
		name = "local"
	}
	return Target{
		Name:           name,
		Host:           cfg.Host,
		Cwd:            cfg.Cwd,
		Venv:           cfg.Venv,
		ReadOnly:       cfg.ReadOnly,
		ConnectTimeout: cfg.ConnectTimeout,
	}
}

func SaveLocalUpdates(start string, updates map[string]interface{}) error {
	localPath := GetLocalConfigFile(start)
	raw, err := parseRawConfig(localPath)
	if err != nil {
		raw = make(map[string]interface{})
	}
	for k, v := range updates {
		raw[k] = v
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	return os.WriteFile(localPath, append(out, '\n'), 0644)
}

type AuditEntry struct {
	TS         string `json:"ts"`
	Cmd        string `json:"cmd"`
	Target     string `json:"target"`
	Path       string `json:"path,omitempty"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
}

func AuditLogPath() string {
	dir := GlobalConfigDir()
	_ = os.MkdirAll(dir, 0755)
	return filepath.Join(dir, "audit.jsonl")
}

func RecordAudit(cmdName, targetName, path string, code int, durMs int64) {
	ent := AuditEntry{
		TS:         time.Now().Format("2006-01-02 15:04:05"),
		Cmd:        cmdName,
		Target:     targetName,
		Path:       path,
		ExitCode:   code,
		DurationMs: durMs,
	}
	raw, err := json.Marshal(ent)
	if err != nil {
		return
	}
	f, err := os.OpenFile(AuditLogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(raw, '\n'))
}

func GetAuditSummary(tail int, clear bool) string {
	p := AuditLogPath()
	if clear {
		_ = os.Remove(p)
		return "OK: Audit log cleared."
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return "No audit entries recorded yet."
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 || (len(lines) == 1 && lines[len(lines)-1] == "") {
		return "No audit entries recorded yet."
	}
	if tail <= 0 {
		tail = 20
	}
	start := 0
	if len(lines) > tail {
		start = len(lines) - tail
	}
	var out []string
	out = append(out, fmt.Sprintf("=== AGENTBOX AUDIT LOG (last %d of %d) ===", len(lines)-start, len(lines)))
	for _, l := range lines[start:] {
		var e AuditEntry
		if json.Unmarshal([]byte(l), &e) == nil {
			out = append(out, fmt.Sprintf("[%s] %-12s | target=%-10s | exit=%d | %dms | %s", e.TS, e.Cmd, e.Target, e.ExitCode, e.DurationMs, e.Path))
		}
	}
	return strings.Join(out, "\n")
}

func AddTarget(start, name, host, cwd, venv string, isDefault, readOnly bool) error {
	localPath := GetLocalConfigFile(start)
	raw, err := parseRawConfig(localPath)
	if err != nil {
		raw = make(map[string]interface{})
	}
	targets, ok := raw["targets"].(map[string]interface{})
	if !ok {
		targets = make(map[string]interface{})
	}
	targets[name] = map[string]interface{}{
		"host":     host,
		"cwd":      cwd,
		"venv":     venv,
		"readonly": readOnly,
	}
	raw["targets"] = targets
	if isDefault || raw["default_target"] == nil || raw["default_target"] == "" {
		raw["default_target"] = name
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(localPath, append(out, '\n'), 0644); err != nil {
		return err
	}
	_ = SyncRules(filepath.Dir(localPath))
	return nil
}

func RemoveTarget(start, name string) bool {
	localPath := GetLocalConfigFile(start)
	raw, err := parseRawConfig(localPath)
	if err != nil {
		return false
	}
	targets, ok := raw["targets"].(map[string]interface{})
	if !ok {
		return false
	}
	if _, exists := targets[name]; !exists {
		return false
	}
	delete(targets, name)
	raw["targets"] = targets
	if def, _ := raw["default_target"].(string); def == name {
		nextDef := ""
		for k := range targets {
			nextDef = k
			break
		}
		raw["default_target"] = nextDef
	}
	out, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(localPath, append(out, '\n'), 0644)
	_ = SyncRules(filepath.Dir(localPath))
	return true
}

func SetDefaultTarget(start, name string) bool {
	localPath := GetLocalConfigFile(start)
	raw, err := parseRawConfig(localPath)
	if err != nil {
		return false
	}
	raw["default_target"] = name
	out, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(localPath, append(out, '\n'), 0644)
	_ = SyncRules(filepath.Dir(localPath))
	return true
}

func SetTargetReadOnly(start, name string, readOnly bool) bool {
	localPath := GetLocalConfigFile(start)
	raw, err := parseRawConfig(localPath)
	if err != nil {
		return false
	}
	targets, ok := raw["targets"].(map[string]interface{})
	if !ok {
		return false
	}
	tMap, ok := targets[name].(map[string]interface{})
	if !ok {
		return false
	}
	tMap["readonly"] = readOnly
	targets[name] = tMap
	raw["targets"] = targets
	out, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(localPath, append(out, '\n'), 0644)
	_ = SyncRules(filepath.Dir(localPath))
	return true
}

func AddTask(start, name, command string) error {
	localPath := GetLocalConfigFile(start)
	raw, err := parseRawConfig(localPath)
	if err != nil {
		raw = make(map[string]interface{})
	}
	tasks, ok := raw["tasks"].(map[string]interface{})
	if !ok {
		tasks = make(map[string]interface{})
	}
	tasks[name] = command
	raw["tasks"] = tasks
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(localPath, append(out, '\n'), 0644); err != nil {
		return err
	}
	_ = SyncRules(filepath.Dir(localPath))
	return nil
}

func RemoveTask(start, name string) bool {
	localPath := GetLocalConfigFile(start)
	raw, err := parseRawConfig(localPath)
	if err != nil {
		return false
	}
	tasks, ok := raw["tasks"].(map[string]interface{})
	if !ok {
		return false
	}
	if _, exists := tasks[name]; !exists {
		return false
	}
	delete(tasks, name)
	raw["tasks"] = tasks
	out, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(localPath, append(out, '\n'), 0644)
	_ = SyncRules(filepath.Dir(localPath))
	return true
}

func renderAgentboxProtocol(cfg *Config, targetDir string, withBridge bool) string {
	absDir := targetDir
	if abs, err := filepath.Abs(targetDir); err == nil {
		absDir = abs
	}
	var b strings.Builder
	b.WriteString("# 🛡️ MANDATORY PROTOCOL: Local & Remote Execution via AgentBox CLI\n\n")
	b.WriteString("> [!IMPORTANT]\n")
	b.WriteString("> **NEED-TO-KNOW & ZERO-ESCAPING PROTOCOL:**\n")
	b.WriteString("> - DO NOT read or edit `.agentbox.json` directly (Need-to-Know: use `-t <target>` and `agentbox task`).\n")
	b.WriteString("> - NEVER read full files, run raw grep/find, cat, or dump noisy git diffs/builds. Use `agentbox` tools.\n")
	b.WriteString("> - **Zero-Escaping on Windows:** NEVER pass code or scripts inside raw CLI quotes (`\"...\"`). Prefer `agentbox task <name> [args]`, `--file` (write via native `write_file` -> pass path), or `--base64`.\n")
	b.WriteString(fmt.Sprintf("> - **Working dir & Session Daemon:** Run `agentbox -C %q` (or `agentbox` from the folder containing this `agentbox.md`) once at session start — it auto-detects non-interactive/AI mode, starts a background session daemon bound to your caller path (keeping SSH connections open across calls for 30 min), and remembers the project directory for all subsequent `agentbox <cmd>` calls.\n", absDir))
	b.WriteString("> - **Multi-host:** Use `agentbox -t <target> <command> [args]` (e.g. `agentbox -t remote tree --depth 1`). Without `-t`, runs on default target.\n")
	b.WriteString("> - **Read-Only Targets:** Targets marked `(read-only)` STRICTLY forbid any modifications (`write`, `patch`, `rm`, `mv`, `sync push`, `pip`) and code executions (`run`, `py`, `spawn`, `test`, `task`). Use ONLY Inspect & Navigate tools (`view`, `outline`, `get-fn`, `find-fn`, `refs`, `tree`, `grep`, `diff`, `git-*`, `sync pull`, `graphify-query`).\n\n")

	b.WriteString("<!-- AGENTBOX_TARGETS_START -->\n")
	b.WriteString("##### 🌐 Available Execution Targets:\n")
	if len(cfg.Targets) == 0 {
		b.WriteString("* `local` (active)\n")
	} else {
		defName := cfg.DefaultTarget
		for k, t := range cfg.Targets {
			active := ""
			if k == defName {
				active = " (active)"
			}
			ro := ""
			if t.ReadOnly {
				ro = " (read-only)"
			}
			b.WriteString(fmt.Sprintf("* `%s`%s%s — host=`%s`, cwd=`%s`\n", k, active, ro, t.Host, t.Cwd))
		}
	}
	b.WriteString("<!-- AGENTBOX_TARGETS_END -->\n\n")

	b.WriteString("### 🧰 AgentBox Toolset:\n\n")
	b.WriteString("#### 1. Inspect & Navigate\n")
	b.WriteString("* `agentbox view <file> --start N --end M` (or `--tail N`) — line slice with 1-indexed numbers.\n")
	b.WriteString("* `agentbox outline <file>` — AST outline of classes/structs/traits/functions for Python, Go, and Rust (~120 tokens vs 3000).\n")
	b.WriteString("* `agentbox get-fn <file> <name>` — extracts exact function, `Class.method`, or Rust `Type::method` (Python, Go, Rust).\n")
	b.WriteString("* `agentbox refs <sym>` / `agentbox find-fn <sym>` — locate symbol definitions and usages across project.\n")
	b.WriteString("* `agentbox tree [path] [--depth N]` — compact directory tree.\n")
	b.WriteString("* `agentbox grep \"<query>\" [path] [-F] [-l]` — text search (`-F`: exact text, `-l`: file names only).\n")
	b.WriteString("* `agentbox graphify-query \"<query>\" [path] [--max-tokens N]` — architecture map & symbol relations (auto-builds if missing).\n")
	b.WriteString("* `agentbox graphify-build [path] [--deep]` — force (re)build knowledge graph of target project.\n")
	b.WriteString("* `agentbox graphify-install [--upgrade]` — silently provision/upgrade graphify engine.\n")
	b.WriteString("* `agentbox graphify-open [path]` — open interactive graph in local browser (Remote-Compute, Local-Artifact).\n\n")

	b.WriteString("#### 2. Edit, Write & Sync (Safe Payloads: `--file` or `--base64` ONLY)\n")
	b.WriteString("* `agentbox patch-lines <file> --start N --end M --file <path> | --base64 <b64>` — replaces line slice `[N..M]` with auto-backup & syntax/AST check (Python, Go, Rust, JSON).\n")
	b.WriteString("* `agentbox write <file> --file <path> | --base64 <b64> [--append]` / `agentbox write-files` — writes/appends single or multiple files safely.\n")
	b.WriteString("* `agentbox cp <src> <dest>` — copies file directly between targets or local workspace (`[target:]path`).\n")
	b.WriteString("* `agentbox mv <src> <dest>` — moves or renames file/directory safely with UTF-8 paths.\n")
	b.WriteString("* `agentbox rm <path>... [-r]` — removes files or directories (`-r` for recursive) safely with UTF-8 paths.\n")
	b.WriteString("* `agentbox patch <file> --old-file <old> --new-file <new>` — atomic search-and-replace.\n")
	b.WriteString("* `agentbox rollback <file>` — restores previous version from backup.\n")
	b.WriteString("* `agentbox sync status | push | pull [--dry-run] [--force]` — two-way project sync.\n\n")

	b.WriteString("#### 3. Test & Execute (Silent Runners)\n")
	b.WriteString("* `agentbox test \"<cmd>\" | --file <path> | --base64 <b64>` — silences passing tests, extracts high-signal failure diagnostics for Python, Go, and Rust (prefer `agentbox task <name>`).\n")
	b.WriteString("* `agentbox run \"<cmd>\" | --file <path> | --base64 <b64>` — silent build/script runner.\n")
	b.WriteString("* `agentbox spawn \"<cmd>\" | --file <path>` / `agentbox logs <id> -f` / `agentbox kill <id>` — background tasks.\n")
	b.WriteString("* `agentbox pip <args>` — runs pip in isolated project venv.\n")
	b.WriteString("* `agentbox diff [file]` / `agentbox git-status` / `agentbox git-log -n N` / `agentbox git-view <file> [rev]` / `agentbox git-fn-history <file> <fn>` — token-efficient git info.\n\n")

	b.WriteString("#### 4. Verified Project Recipes & Session Daemon\n")
	b.WriteString("* `agentbox task` — lists available project recipes (`agentbox task <name> [args]`).\n")
	b.WriteString("* `agentbox batch --file <steps.json>` — runs multiple commands sequentially in a single call.\n")
	b.WriteString("* `agentbox` / `agentbox --bridge` / `agentbox --no-bridge` — auto-detects AI (starts path-bound background session daemon) vs interactive TTY human (starts Clipboard UI Bridge) and prints mode + reason.\n")
	b.WriteString("* `agentbox daemon status | stop [host]` — manage active path-bound session daemons & SSH bridges.\n\n")

	b.WriteString("<!-- AGENTBOX_TASKS_START -->\n")
	b.WriteString("##### 📋 Verified Project Recipes (Auto-Memoized):\n")
	if len(cfg.Tasks) == 0 {
		b.WriteString("* _(No custom tasks defined yet — add with `agentbox task add <name> <cmd>`)_\n")
	} else {
		for k, v := range cfg.Tasks {
			b.WriteString(fmt.Sprintf("* `agentbox task %s` — `%s`\n", k, v))
		}
	}
	b.WriteString("<!-- AGENTBOX_TASKS_END -->\n\n")

	b.WriteString("### ⚡ Pre-Flight Checklist before execution:\n")
	b.WriteString(fmt.Sprintf("1. Working Dir: Are you in the folder with `agentbox.md` (or did you initialize session with `agentbox -C %q`)?\n", absDir))
	b.WriteString("2. Zero-Escaping on Windows: Did you use `agentbox py --base64`, `task`, or `--file` instead of raw shell quotes?\n")
	b.WriteString("3. Context Guard: Did you use `outline` / `get-fn` / `py` instead of dumping full files into context?\n")
	b.WriteString("4. Remote Target: Did you pass `-t <target>` (e.g. `agentbox -t remote <cmd>`) when targeting a remote server?\n")
	b.WriteString("5. Read-Only Guard: Is the target marked `read-only`? If yes, use ONLY Inspect & Navigate tools (no edits/runs/push).\n")

	if withBridge {
		b.WriteString("\n### 📋 Clipboard Bridge Mode (Web Chat Integration):\n")
		b.WriteString("* Your responses are monitored by a local Windows Clipboard Bridge.\n")
		b.WriteString("* To inspect files or run checks, output exact `agentbox ...` lines inside a single fenced code block (multiple commands on separate lines are executed sequentially in one pass).\n")
		b.WriteString("* To apply complex multi-file Python edits in one step, output a single fenced `python` block starting with `# FIX:` on the first line (avoid nested ``` backtick fences inside the block).\n")
		b.WriteString("* **Max `# FIX:` payload size: <= 5500 characters** (web chat code blocks truncate around ~7000 chars). Split larger edits into sequential `# FIX:` steps.\n")
		b.WriteString("* Keep explanations concise so the user or bridge can act immediately.\n")
	}
	return b.String()
}

func SyncRules(targetDir string) []string {
	if targetDir == "" {
		targetDir = "."
	}
	cfg := LoadConfig(targetDir)
	var updated []string
	if _, err := os.Stat(filepath.Join(targetDir, "agentbox.md")); err == nil {
		_ = os.WriteFile(filepath.Join(targetDir, "agentbox.md"), []byte(renderAgentboxProtocol(cfg, targetDir, false)), 0644)
		updated = append(updated, "agentbox.md")
	}
	if _, err := os.Stat(filepath.Join(targetDir, "agentbox_bridge.md")); err == nil {
		_ = os.WriteFile(filepath.Join(targetDir, "agentbox_bridge.md"), []byte(renderAgentboxProtocol(cfg, targetDir, true)), 0644)
		updated = append(updated, "agentbox_bridge.md")
	}
	return updated
}

func GenerateRules(kind, targetDir string) []string {
	if targetDir == "" {
		targetDir = "."
	}
	cfg := LoadConfig(targetDir)
	_ = os.WriteFile(filepath.Join(targetDir, "agentbox.md"), []byte(renderAgentboxProtocol(cfg, targetDir, false)), 0644)
	_ = os.WriteFile(filepath.Join(targetDir, "agentbox_bridge.md"), []byte(renderAgentboxProtocol(cfg, targetDir, true)), 0644)
	return []string{"agentbox.md", "agentbox_bridge.md"}
}
