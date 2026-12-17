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
	var b strings.Builder
	b.WriteString("# AgentBox CLI Protocol\n\n")
	if withBridge {
		b.WriteString("* **Session & Scope:** Use `agentbox` exclusively for all file, search, git, and shell operations (`-t <target>` for remote hosts).\n")
	} else {
		b.WriteString("* **Session & Scope:** Initialize with `agentbox -C <dir>` if outside project root. Use `agentbox` exclusively for all file, search, git, and shell operations (`-t <target>` for remote hosts).\n")
	}
	b.WriteString("* **Safe Payloads (Zero Quote Escaping):** NEVER pass complex quotes or multi-line code inline (`agentbox py \"...\"` or `run \"python -c ...\"`). Use `# FIX:`, `# PATCH:`, `--file <path>`, or `<< 'EOF'` heredoc.\n")
	b.WriteString("* **Strict CLI Only:** Never invoke `agentbox mcp` (removed); use only the commands listed below.\n")
	b.WriteString("* **Read-Only (`(read-only)`):** Inspection commands only (`view`, `outline`, `get-fn`, `find-fn`, `refs`, `tree`, `grep`, `diff`, `git-*`, `sync pull`, `graphify-query`).\n\n")

	b.WriteString("<!-- AGENTBOX_TARGETS_START -->\n")
	b.WriteString("### Targets\n")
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

	b.WriteString("<!-- AGENTBOX_TASKS_START -->\n")
	b.WriteString("### Recipes\n")
	if len(cfg.Tasks) == 0 {
		b.WriteString("* _(Add recipes via `agentbox task add <name> <cmd>`)_\n")
	} else {
		for k, v := range cfg.Tasks {
			b.WriteString(fmt.Sprintf("* `agentbox task %s` — `%s`\n", k, v))
		}
	}
	b.WriteString("<!-- AGENTBOX_TASKS_END -->\n\n")

	b.WriteString("### Commands\n")
	b.WriteString("* **Inspect:** `view <file> --start N --end M` (or `--tail N`) | `outline <file>` | `get-fn <file> <name>` | `find-fn <name>` | `refs <sym>` | `tree [path] [--depth N]` | `grep \"<q>\"|-e <p>|- [path] [-F] [-l]` | `graphify-query \"<q>\" [path]`\n")
	b.WriteString("* **Edit:** `patch-lines <file> --start N --end M --file|-` | `patch <file> --old-file <f1> --new-file <f2>` | `write <file> --file|- [--append]` | `cp <src> <dst>` | `mv <src> <dst>` | `rm <path>... [-r]` | `rollback <file>` | `sync status|push|pull`\n")
	b.WriteString("* **Exec/Git:** `task <name> [args]` | `test \"<cmd>\"|--file|-` | `run \"<cmd>\"|--file|-` | `py \"<code>\"|--file|-` | `spawn \"<cmd>\"` | `logs <id> -f` | `kill <id>` | `git-status` | `diff [file]` | `git-log -n N` | `git-view <file> [rev]` | `git-fn-history <file> <fn>` | `batch --file <steps.json>`\n")

	if withBridge {
		b.WriteString("\n### Clipboard Bridge Mode\n")
		b.WriteString("* Output `agentbox ...` lines inside a single fenced code block (executed sequentially; supports `<< 'EOF'` heredoc).\n")
		b.WriteString("* **Preferred Edits (`# PATCH:`):** Output a fenced block starting with `# PATCH:` (optional `-t <target>`) using `<<< FILE: <path>`, `<<< SEARCH`, `===`, `>>>` blocks (zero escaping, syntax-checked, atomic rollback).\n")
		b.WriteString("* **Scripted Edits (`# FIX:`):** For complex generation/regex refactors, output a fenced `python` block starting with `# FIX:` (built-in `patch_text(path, old, new)` & `patch_lines(path, start, end, text)` available).\n")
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
