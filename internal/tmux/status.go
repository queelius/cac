package tmux

import (
	"regexp"
	"strings"
	"time"
)

// Status represents the observable lifecycle/activity state of a session.
type Status string

const (
	StatusWorking Status = "working"
	StatusWaiting Status = "waiting"
	StatusIdle    Status = "idle"
	StatusExited  Status = "exited"
)

var (
	// Common interactive approval / prompt cues across Claude Code, Codex, agy, and shells.
	waitingPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(allow|approve|permit)\b.*\?`),
		regexp.MustCompile(`(?i)\bdo you want to\b`),
		regexp.MustCompile(`(?i)\bproceed\s*\?`),
		regexp.MustCompile(`(?i)\bcontinue\s*\?`),
		regexp.MustCompile(`(?i)\bconfirm\b.*\?`),
		regexp.MustCompile(`(?i)\[(y/n|n/y|yes/no)\]`),
		regexp.MustCompile(`(?i)\((y/n|n/y)\)`),
		regexp.MustCompile(`(?i)yes,\s*allow`),
		regexp.MustCompile(`(?i)press enter to`),
		regexp.MustCompile(`(?i)enter to confirm`),
		regexp.MustCompile(`(?i)waiting for (approval|confirmation|input)`),
	}

	// Common active-work indicators (spinners, running states).
	workingPatterns = []*regexp.Regexp{
		regexp.MustCompile(`[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷]`),
		regexp.MustCompile(`(?i)\besc to interrupt\b`),
		regexp.MustCompile(`(?i)\b(thinking|working|reasoning|running)\.\.\.`),
	}

	ansiRegexp = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]|\x1b\][^\x07]*(\x07|\x1b\\)`)
)

// StripANSI removes ANSI escape sequences from terminal output.
func StripANSI(s string) string {
	return ansiRegexp.ReplaceAllString(s, "")
}

// ClassifyStatus determines the session status using:
// 1. paneDead -> exited
// 2. explicit @cac_status hook (when valid and not superseded by newer terminal bursts)
// 3. terminal content + recent activity heuristics
func ClassifyStatus(paneDead bool, hookStatus string, hookTS int64, lastActivity int64, screenText string, now time.Time) Status {
	if paneDead {
		return StatusExited
	}

	nowSec := now.Unix()
	idleSec := int64(0)
	if lastActivity > 0 && nowSec >= lastActivity {
		idleSec = nowSec - lastActivity
	}

	// Explicit hook override (e.g., from `cac status waiting` or Claude Code hooks).
	if hs, ok := ParseStatus(hookStatus); ok && hs != StatusExited {
		// Trust the hook if it was set at/after the last activity, or if activity isn't actively bursting now.
		if hookTS >= lastActivity-2 || idleSec >= 4 {
			return hs
		}
	}

	// Inspect the bottom non-empty lines of the pane.
	lines := lastNonEmptyLines(StripANSI(screenText), 10)
	tail := strings.Join(lines, "\n")

	for _, re := range workingPatterns {
		if re.MatchString(tail) {
			return StatusWorking
		}
	}

	for _, re := range waitingPatterns {
		if re.MatchString(tail) {
			return StatusWaiting
		}
	}

	if lastActivity > 0 && idleSec <= 3 {
		return StatusWorking
	}

	return StatusIdle
}

// ParseStatus normalizes a user/hook status string.
func ParseStatus(s string) (Status, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "working", "busy", "running":
		return StatusWorking, true
	case "waiting", "attention", "input", "prompt":
		return StatusWaiting, true
	case "idle", "done", "ready":
		return StatusIdle, true
	case "exited", "dead", "stopped":
		return StatusExited, true
	default:
		return "", false
	}
}

func lastNonEmptyLines(s string, max int) []string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	nonEmpty := make([]string, 0, max)
	for i := len(raw) - 1; i >= 0 && len(nonEmpty) < max; i-- {
		line := strings.TrimSpace(raw[i])
		if line != "" {
			nonEmpty = append(nonEmpty, line)
		}
	}
	// Reverse back into chronological order
	for i, j := 0, len(nonEmpty)-1; i < j; i, j = i+1, j-1 {
		nonEmpty[i], nonEmpty[j] = nonEmpty[j], nonEmpty[i]
	}
	return nonEmpty
}

// TailPreview returns the last n non-empty cleaned lines of screen output.
func TailPreview(screenText string, maxLines int) []string {
	return lastNonEmptyLines(StripANSI(screenText), maxLines)
}
