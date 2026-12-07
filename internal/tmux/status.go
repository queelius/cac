package tmux

import (
	"regexp"
	"strings"
	"time"
	"unicode"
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
	urlRegexp  = regexp.MustCompile(`https?://[^\s"'<>)\]]+`)

	// Remote control & live agent web-link patterns (Claude Code, Antigravity, Codex, tunnels).
	remoteURLPatterns = []*regexp.Regexp{
		regexp.MustCompile(`^https://claude\.ai/code/\S+`),
		regexp.MustCompile(`^https://[^/]*antigravity[^/]*/\S+`),
		regexp.MustCompile(`^https://chatgpt\.com/codex/\S+`),
		regexp.MustCompile(`^https://[^/]+\.(trycloudflare\.com|ngrok-free\.app|ngrok\.io|ts\.net)(/\S*)?$`),
	}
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
		if hookTS >= lastActivity-2 || idleSec >= 4 {
			return hs
		}
	}

	// Inspect the bottom non-empty lines of the pane (including TUI chrome, since prompts live there).
	lines := lastNonEmptyLines(StripANSI(screenText), 12)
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
	for i, j := 0, len(nonEmpty)-1; i < j; i, j = i+1, j-1 {
		nonEmpty[i], nonEmpty[j] = nonEmpty[j], nonEmpty[i]
	}
	return nonEmpty
}

// isTUIChromeLine identifies static bottom status bars, box rules, and empty prompts
// from claude/codex/agy so TailPreview surfaces actual agent output instead of "? for shortcuts".
func isTUIChromeLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return true
	}
	// Bare prompt chars
	switch trimmed {
	case ">", "❯", "›", "$", "%", "#":
		return true
	}

	// Pure Unicode box-drawing rules (e.g. "─────── prepared-in-advance ─")
	// Never treat lines containing LaTeX backslashes or math delimiters as horizontal rules.
	if !strings.ContainsAny(trimmed, `\$`) {
		boxCount := 0
		asciiRuleCount := 0
		total := 0
		for _, r := range trimmed {
			if unicode.IsSpace(r) {
				continue
			}
			total++
			switch r {
			case '─', '━', '═', '│', '╭', '╰', '╮', '╯', '·':
				boxCount++
			case '-', '_', '=':
				asciiRuleCount++
			}
		}
		if total > 0 && boxCount*100/total >= 60 {
			return true
		}
		if total >= 4 && asciiRuleCount == total {
			return true
		}
	}

	low := strings.ToLower(trimmed)
	for _, noise := range []string{
		"? for shortcuts",
		"shift+tab to cycle",
		"bypass permissions on",
		"← for agents",
		"esc to cancel",
		"esc to interrupt",
		"esc to dismiss",
		"ask codex to do anything",
		"new task? /clear",
		"tab to queue",
	} {
		if strings.Contains(low, noise) {
			return true
		}
	}

	// Agent model footer line like "auto · Gemini 4 Neon · high"
	if strings.Contains(low, " · ") && (strings.Contains(low, "gemini") || strings.Contains(low, "claude") || strings.Contains(low, "gpt") || strings.Contains(low, "opus") || strings.Contains(low, "sonnet")) && len(trimmed) < 70 {
		return true
	}
	return false
}

// TailPreview returns the last maxLines meaningful (non-chrome) lines of screen output.
// Falls back to raw non-empty lines if the screen only contains chrome/prompts.
func TailPreview(screenText string, maxLines int) []string {
	clean := StripANSI(screenText)
	raw := strings.Split(strings.ReplaceAll(clean, "\r\n", "\n"), "\n")
	picked := make([]string, 0, maxLines)
	for i := len(raw) - 1; i >= 0 && len(picked) < maxLines; i-- {
		line := strings.TrimSpace(raw[i])
		if line == "" || isTUIChromeLine(line) {
			continue
		}
		picked = append(picked, line)
	}
	if len(picked) == 0 {
		return lastNonEmptyLines(clean, maxLines)
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return picked
}

// CleanTranscript strips ANSI codes and removes static TUI footer/border chrome lines,
// returning readable Markdown/LaTeX-friendly text for reader views and logs.
// Lines inside display math blocks ($$...$$ or \[...\]) are never stripped.
func CleanTranscript(screenText string) string {
	clean := StripANSI(screenText)
	raw := strings.Split(strings.ReplaceAll(clean, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	blankRun := 0
	inDollarDisplay := false
	inBracketDisplay := false

	for _, line := range raw {
		trimmed := strings.TrimSpace(line)
		inMath := inDollarDisplay || inBracketDisplay

		if trimmed == "" {
			if inMath {
				continue
			}
			blankRun++
			if blankRun <= 2 {
				out = append(out, "")
			}
			continue
		}

		// Update math block state before deciding chrome filtering.
		dollarCount := strings.Count(trimmed, "$$")
		opensBracket := strings.Contains(trimmed, `\[`)
		closesBracket := strings.Contains(trimmed, `\]`)

		if !inMath && dollarCount == 0 && !opensBracket && isTUIChromeLine(trimmed) {
			continue
		}

		blankRun = 0
		out = append(out, strings.TrimRight(line, " \t"))

		if dollarCount%2 == 1 {
			inDollarDisplay = !inDollarDisplay
		}
		if opensBracket && !closesBracket {
			inBracketDisplay = true
		} else if closesBracket {
			inBracketDisplay = false
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// DetectRemoteURL scans terminal text for the most recent remote-control URL
// (Claude Code remote control, Antigravity remote, Codex cloud, or live tunnel URLs).
func DetectRemoteURL(screenText string) string {
	clean := StripANSI(screenText)
	matches := urlRegexp.FindAllString(clean, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		u := strings.TrimRight(matches[i], ".,;:!?)`")
		for _, re := range remoteURLPatterns {
			if re.MatchString(u) {
				return u
			}
		}
	}
	return ""
}
