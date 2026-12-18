package policy

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/richardsondx/IronLark/internal/core"
	"mvdan.cc/sh/v3/syntax"
)

var (
	safeCommands = map[string][]string{
		"cat":        nil,
		"ls":         nil,
		"pwd":        nil,
		"printf":     nil,
		"id":         nil,
		"whoami":     nil,
		"uname":      nil,
		"ps":         nil,
		"ss":         nil,
		"lsof":       nil,
		"df":         nil,
		"du":         nil,
		"free":       nil,
		"grep":       nil,
		"rg":         nil,
		"head":       nil,
		"tail":       nil,
		"stat":       nil,
		"file":       nil,
		"journalctl": nil,
		"find":       nil,
		"git":        {"status", "log", "show", "diff", "rev-parse", "branch"},
		"docker":     {"ps", "logs", "inspect", "images"},
		"systemctl":  {"status", "show", "is-active", "is-failed", "list-units"},
		"sed":        {"-n"},
	}
	highRiskCommands = []string{
		"rm", "dd", "mkfs", "shutdown", "reboot", "iptables", "ufw",
		"firewall-cmd", "killall",
	}
	systemRoots            = []string{"/etc", "/usr", "/var", "/opt", "/lib", "/root", "/srv"}
	sensitivePathFragments = []string{
		".env",
		".npmrc",
		".pypirc",
		"credentials",
		"secret",
		"token",
		"id_rsa",
		"id_ed25519",
		".ssh/",
	}
	sensitivePathSuffixes = []string{
		".pem",
		".key",
		".p12",
		".pfx",
	}
	dangerousShellProfileTargets = []string{
		".bashrc",
		".zshrc",
		".profile",
		".bash_profile",
		"config.fish",
	}
)

type Classifier struct {
	protectedPaths []string
}

func NewClassifier(protectedPaths []string) *Classifier {
	return &Classifier{protectedPaths: protectedPaths}
}

func (c *Classifier) Classify(action core.Action, readOnly bool) (core.RiskReport, error) {
	switch action.Type {
	case core.ActionRunShell:
		report, err := c.classifyCommand(action.Command)
		if err != nil {
			return core.RiskReport{}, err
		}
		if readOnly && action.Detach && report.Level == core.RiskLow {
			report.Level = core.RiskMedium
		}
		if readOnly && report.Level != core.RiskLow {
			report.Reason = "blocked by read-only mode"
		}
		return report, nil
	case core.ActionReadFiles, core.ActionListDir, core.ActionSearchFiles, core.ActionSemanticSearch, core.ActionWebSearch, core.ActionFetchRules, core.ActionFetchOps:
		return core.RiskReport{
			Level:              c.actionPathRisk(action),
			TouchesSystemFiles: c.actionTouchesSystemPath(action),
			RollbackAvailable:  false,
			Reason:             "read-only retrieval tool",
		}, nil
	case core.ActionStartWatcher, core.ActionStartRecovery:
		return core.RiskReport{
			Level:             core.RiskMedium,
			RollbackAvailable: false,
			Reason:            "background operational automation",
		}, nil
	case core.ActionEditFile, core.ActionWriteFile:
		level := c.actionPathRisk(action)
		if level == core.RiskLow {
			level = core.RiskMedium
		}
		return core.RiskReport{
			Level:              level,
			TouchesSystemFiles: c.actionTouchesSystemPath(action),
			RollbackAvailable:  true,
			Reason:             "file write",
		}, nil
	case core.ActionCheckpoint:
		return core.RiskReport{
			Level:             core.RiskMedium,
			RollbackAvailable: true,
			Reason:            "checkpoint snapshot",
		}, nil
	case core.ActionAskUser, core.ActionFinish:
		if action.Type == core.ActionFinish && action.OutputContent != "" {
			return core.RiskReport{Level: core.RiskMedium, Reason: "write /app/results.txt"}, nil
		}
		return core.RiskReport{
			Level:  core.RiskLow,
			Reason: "no system mutation",
		}, nil
	default:
		return core.RiskReport{
			Level:  core.RiskMedium,
			Reason: "unknown action type",
		}, nil
	}
}

func (c *Classifier) NeedsApproval(action core.Action, report core.RiskReport, mode core.ApprovalMode, autoApproveReads bool, readOnly bool) bool {
	if mode == core.ApprovalSuggest {
		return true
	}
	if readOnly && report.Level != core.RiskLow {
		return true
	}
	if report.Level == core.RiskLow && autoApproveReads {
		return false
	}
	if mode == core.ApprovalAgent && report.Level == core.RiskMedium && !readOnly {
		return false
	}
	if mode == core.ApprovalAutoSafe && report.Level == core.RiskLow {
		return false
	}
	return report.Level != core.RiskLow || mode == core.ApprovalConfirm
}

func (c *Classifier) RequiresDoubleConfirm(report core.RiskReport) bool {
	return report.Level == core.RiskHigh
}

func (c *Classifier) classifyCommand(command string) (core.RiskReport, error) {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "command")
	if err != nil {
		return core.RiskReport{}, fmt.Errorf("parse shell command: %w", err)
	}
	report := core.RiskReport{Level: core.RiskLow, Reason: "read-only inspection command"}
	raise := func(level core.RiskLevel, reason string) {
		if report.Level == core.RiskLow || level == core.RiskHigh {
			report.Level = level
			report.Reason = reason
		}
	}
	if isDangerousCommandPattern(command) {
		raise(core.RiskHigh, "command matches dangerous execution pattern")
	}
	// Inspect every stage, including nested commands, so an outer read cannot
	// downgrade a write or hide a destructive operation.
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Stmt:
			if len(n.Redirs) > 0 || n.Background || n.Coprocess {
				raise(core.RiskMedium, "redirected or asynchronous command")
			}
			switch cmd := n.Cmd.(type) {
			case *syntax.BinaryCmd:
				if cmd.Op != syntax.Pipe {
					raise(core.RiskMedium, "compound shell command")
				}
			case *syntax.CallExpr:
				if len(cmd.Assigns) > 0 || len(cmd.Args) == 0 {
					raise(core.RiskMedium, "shell assignment")
					break
				}
				var args []string
				for _, word := range cmd.Args {
					arg, ok := staticWord(word.Parts)
					if !ok {
						raise(core.RiskMedium, "dynamic shell argument")
					}
					args = append(args, arg)
					if c.touchesSystemPath(arg) {
						report.TouchesSystemFiles = true
					}
					if c.isSensitivePath(arg) {
						raise(core.RiskMedium, "protected or sensitive argument")
					}
				}
				if args[0] == "sudo" {
					report.NeedsSudo = true
					raise(core.RiskMedium, "privileged command")
					args = args[1:]
				}
				if len(args) > 0 {
					level, reason := inspectionRisk(args)
					if level != core.RiskLow {
						raise(level, reason)
					}
				}
			default:
				raise(core.RiskMedium, "unsupported shell structure")
			}
		}
		return true
	})
	return report, nil
}

func staticWord(parts []syntax.WordPart) (string, bool) {
	var out strings.Builder
	for _, part := range parts {
		switch v := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(v.Value, "\\{}*?[") {
				return "", false
			}
			out.WriteString(v.Value)
		case *syntax.SglQuoted:
			if v.Dollar {
				return "", false
			}
			out.WriteString(v.Value)
		case *syntax.DblQuoted:
			if v.Dollar {
				return "", false
			}
			arg, ok := staticWord(v.Parts)
			if !ok {
				return "", false
			}
			out.WriteString(arg)
		default:
			return "", false
		}
	}
	return out.String(), true
}

var sedPrint = regexp.MustCompile("^[0-9]+(,[0-9]+)?p$")

func inspectionRisk(args []string) (core.RiskLevel, string) {
	root := args[0]
	if slices.Contains(highRiskCommands, filepath.Base(root)) {
		return core.RiskHigh, "destructive or system-wide command"
	}
	allowed, ok := safeCommands[root]
	if !ok || len(allowed) > 0 && (len(args) < 2 || !slices.Contains(allowed, args[1])) {
		return core.RiskMedium, "command outside inspection list"
	}
	for _, arg := range args[1:] {
		switch root {
		case "ss":
			if strings.HasPrefix(arg, "-") && (strings.ContainsAny(arg, "KD") || strings.HasPrefix(arg, "--kill") || strings.HasPrefix(arg, "--diag")) {
				return core.RiskMedium, "socket mutation or diagnostic file"
			}
		case "lsof":
			if strings.HasPrefix(arg, "-") && strings.Contains(arg, "D") {
				return core.RiskMedium, "device cache control"
			}
		case "find":
			if slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls"}, arg) {
				return core.RiskHigh, "find action can execute or write"
			}
		case "git":
			if strings.HasPrefix(arg, "--out") || strings.HasPrefix(arg, "--config-env") || strings.HasPrefix(arg, "--ext-diff") || strings.HasPrefix(arg, "--exec") || strings.HasPrefix(arg, "--open-files-in-pager") {
				return core.RiskMedium, "git option can write or run a tool"
			}
		case "journalctl":
			if strings.HasPrefix(arg, "--vacuum") || slices.Contains([]string{"--rotate", "--flush", "--sync", "--relinquish-var", "--setup-keys", "--update-catalog"}, arg) || strings.HasPrefix(arg, "--cursor-file") {
				return core.RiskMedium, "journal maintenance"
			}
		case "rg":
			if strings.HasPrefix(arg, "--pre") || strings.HasPrefix(arg, "--hostname-bin") {
				return core.RiskMedium, "external search helper"
			}
		case "sed":
			if len(args) < 3 || !sedPrint.MatchString(args[2]) || (arg != "-n" && strings.HasPrefix(arg, "-")) {
				return core.RiskMedium, "only numeric sed print ranges are inspection"
			}
		case "file":
			if strings.Contains(arg, "C") && strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--compile") {
				return core.RiskMedium, "file database compilation"
			}
		}
	}
	if root == "git" && args[1] == "branch" {
		for _, arg := range args[2:] {
			if !slices.Contains([]string{"-a", "-r", "-v", "-vv", "--all", "--list", "--show-current", "--remotes"}, arg) {
				return core.RiskMedium, "branch modification or unknown option"
			}
		}
	}
	return core.RiskLow, ""
}

func (c *Classifier) pathRisk(path string) core.RiskLevel {
	if c.matchesProtectedPath(path) || c.isSensitivePath(path) {
		return core.RiskMedium
	}
	return core.RiskLow
}

func (c *Classifier) touchesSystemPath(value string) bool {
	for _, root := range systemRoots {
		if strings.HasPrefix(value, root) {
			return true
		}
	}
	return c.matchesProtectedPath(value)
}

func (c *Classifier) IsSensitiveAction(action core.Action) bool {
	if c.actionTouchesSensitivePath(action) {
		return true
	}
	if action.Type == core.ActionRunShell {
		return c.commandLooksSensitive(action.Command)
	}
	return false
}

func (c *Classifier) actionTouchesSensitivePath(action core.Action) bool {
	if c.isSensitivePath(action.Path) {
		return true
	}
	for _, path := range action.Paths {
		if c.isSensitivePath(path) {
			return true
		}
	}
	return false
}

func (c *Classifier) isSensitivePath(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return false
	}
	if c.matchesProtectedPath(value) {
		return true
	}
	for _, suffix := range sensitivePathSuffixes {
		if strings.HasSuffix(value, suffix) {
			return true
		}
	}
	for _, fragment := range sensitivePathFragments {
		if strings.Contains(value, fragment) {
			return true
		}
	}
	return false
}

func (c *Classifier) commandLooksSensitive(command string) bool {
	lower := strings.ToLower(command)
	for _, fragment := range sensitivePathFragments {
		if strings.Contains(lower, fragment) {
			return true
		}
	}
	for _, suffix := range sensitivePathSuffixes {
		if strings.Contains(lower, suffix) {
			return true
		}
	}
	return false
}

func (c *Classifier) matchesProtectedPath(value string) bool {
	for _, pattern := range c.protectedPaths {
		if strings.HasPrefix(pattern, "/") {
			matched, _ := filepath.Match(pattern, value)
			if matched || strings.HasPrefix(value, pattern) {
				return true
			}
			continue
		}
		if filepath.Base(value) == pattern {
			return true
		}
	}
	return false
}

func isDangerousCommandPattern(command string) bool {
	lower := strings.ToLower(strings.TrimSpace(command))
	if lower == "" {
		return false
	}
	if (strings.Contains(lower, "curl ") || strings.Contains(lower, "wget ")) &&
		(strings.Contains(lower, "| sh") || strings.Contains(lower, "| bash")) {
		return true
	}
	if (strings.Contains(lower, ">>") || strings.Contains(lower, "tee") || strings.Contains(lower, "sed -i")) &&
		targetsShellProfile(lower) {
		return true
	}
	return false
}

func targetsShellProfile(command string) bool {
	for _, target := range dangerousShellProfileTargets {
		if strings.Contains(command, target) {
			return true
		}
	}
	return false
}

func actionPaths(action core.Action) []string {
	if action.Path == "" {
		return action.Paths
	}
	return append([]string{action.Path}, action.Paths...)
}

func (c *Classifier) actionPathRisk(action core.Action) core.RiskLevel {
	paths := actionPaths(action)
	level := core.RiskLow
	for _, path := range paths {
		pathLevel := c.pathRisk(path)
		if pathLevel == core.RiskMedium {
			level = core.RiskMedium
		}
	}
	return level
}

func (c *Classifier) actionTouchesSystemPath(action core.Action) bool {
	paths := actionPaths(action)
	for _, path := range paths {
		if c.touchesSystemPath(path) {
			return true
		}
	}
	return false
}
