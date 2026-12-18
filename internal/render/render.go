package render

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/richardsondx/IronLark/internal/checkpoints"
	ctxpkg "github.com/richardsondx/IronLark/internal/context"
	"github.com/richardsondx/IronLark/internal/core"
	"github.com/richardsondx/IronLark/internal/patches"
	"github.com/richardsondx/IronLark/internal/sessions"
	"golang.org/x/term"
)

type approvalKeyKind int

const (
	approvalKeyUnknown approvalKeyKind = iota
	approvalKeyEnter
	approvalKeyUp
	approvalKeyDown
	approvalKeyEscape
	approvalKeyTab
	approvalKeyShiftTab
)

type approvalKey struct {
	Kind approvalKeyKind
}

type Renderer struct {
	In    *bufio.Reader
	Out   io.Writer
	Err   io.Writer
	JSON  bool
	Color bool
	rawIn *os.File

	secretVisible   bool
	streamingActive bool
	streamStdout    bool
	streamStderr    bool
}

type UI interface {
	Snapshot(snapshot ctxpkg.Snapshot) error
	Response(response core.LLMResponse) error
	PlannedActions(actions []core.Action, previews []core.RiskReport)
	ActionProgress(action core.Action)
	StreamActionOutput(action core.Action, chunk core.ActionOutputChunk)
	ApprovalPrompt(action core.Action, report core.RiskReport)
	Result(result core.ActionResult)
	Narrate(event core.NarrativeEvent)
	BeginThinking(label string)
	EndThinking()
	SetInteraction(mode core.InteractionMode)
	SetApproval(mode core.ApprovalMode)
	SetModelContext(provider, model string, options []string)
	SetOpsSummary(summary string)
	SetContextUsage(used, max int)
	SetSecretVisibility(visible bool)
	SecretVisibility() string
	ClearScreen()
	Sessions(records []sessions.Record) error
	Patches(records []patches.Record) error
	Checkpoints(records []checkpoints.Record) error
	PromptChoice() (string, error)
	PromptApprovalChoice(current core.RiskLevel) (core.ApprovalDecision, error)
	CollectUserInput(action core.Action) (core.ActionResult, error)
	Confirm(label string, double bool) (bool, error)
	ReadPrompt(prefix string) (string, error)
	Message(text string)
	MessageJSON(v any) error
}

func New(in io.Reader, out, err io.Writer, jsonOutput bool, colorMode string) *Renderer {
	renderer := &Renderer{
		In:    bufio.NewReader(in),
		Out:   out,
		Err:   err,
		JSON:  jsonOutput,
		Color: shouldUseColor(out, jsonOutput, colorMode),
	}
	if file, ok := in.(*os.File); ok {
		renderer.rawIn = file
	}
	return renderer
}

func (r *Renderer) Snapshot(snapshot ctxpkg.Snapshot) error {
	if r.JSON {
		return r.encode(snapshot)
	}
	fmt.Fprintln(r.Out, "Inspecting:")
	for key, value := range snapshot.System {
		fmt.Fprintf(r.Out, "- %s: %v\n", key, value)
	}
	if snapshot.Repo.Detected {
		fmt.Fprintf(r.Out, "\nRepo: %s\n", snapshot.Repo.Root)
		if snapshot.Repo.GitStatus != "" {
			fmt.Fprintf(r.Out, "%s\n", snapshot.Repo.GitStatus)
		}
		if len(snapshot.Repo.DetectedStack) > 0 {
			fmt.Fprintf(r.Out, "Stack: %s\n", strings.Join(snapshot.Repo.DetectedStack, ", "))
		}
	}
	return nil
}

func (r *Renderer) Response(response core.LLMResponse) error {
	if r.JSON {
		return r.encode(response)
	}
	fmt.Fprintf(r.Out, "%s: %s\n", r.label("Summary"), response.Summary)
	if len(response.Findings) > 0 {
		fmt.Fprintf(r.Out, "\n%s:\n", r.heading("Findings"))
		for idx, finding := range response.Findings {
			fmt.Fprintf(r.Out, "%s %s\n", r.accent(fmt.Sprintf("%d.", idx+1)), finding)
		}
	}
	return nil
}

func (r *Renderer) PlannedActions(actions []core.Action, previews []core.RiskReport) {
	if len(actions) == 0 {
		return
	}
	fmt.Fprintf(r.Out, "\n%s:\n", r.heading("Proposed actions"))
	for idx, action := range actions {
		report := core.RiskReport{}
		if idx < len(previews) {
			report = previews[idx]
		}
		target := action.Command
		if target == "" {
			target = action.Path
		}
		if target == "" {
			target = action.Query
		}
		if target == "" && len(action.Paths) > 0 {
			target = strings.Join(action.Paths, ", ")
		}
		fmt.Fprintf(r.Out, "%s %s\n", r.actionTag(string(action.Type)), target)
		fmt.Fprintf(r.Out, "  %s: %s | %s: %t | %s: %t | %s: %t\n",
			r.label("Risk"), r.riskLevel(report.Level),
			r.label("Needs sudo"), report.NeedsSudo,
			r.label("Touches system files"), report.TouchesSystemFiles,
			r.label("Rollback available"), report.RollbackAvailable)
		if action.Reason != "" {
			fmt.Fprintf(r.Out, "  %s: %s\n", r.label("Why"), action.Reason)
		}
		if action.Type == core.ActionEditFile && action.PatchUnifiedDiff != "" {
			fmt.Fprintf(r.Out, "  %s:\n", r.label("Diff"))
			for _, line := range strings.Split(strings.TrimSpace(action.PatchUnifiedDiff), "\n") {
				fmt.Fprintf(r.Out, "    %s\n", r.formatDiffLine(line))
			}
		}
		if action.Type == core.ActionWriteFile {
			fmt.Fprintf(r.Out, "  %s: %d bytes\n", r.label("Content"), len(action.Content))
			if strings.TrimSpace(action.FileMode) != "" {
				fmt.Fprintf(r.Out, "  %s: %s\n", r.label("Mode"), action.FileMode)
			}
		}
	}
}

func (r *Renderer) ActionProgress(action core.Action) {
	if r.JSON {
		return
	}
	r.streamingActive = true
	r.streamStdout = false
	r.streamStderr = false
	target := action.Title
	if target == "" {
		target = action.Command
	}
	if target == "" {
		target = action.Path
	}
	if target == "" {
		target = action.Query
	}
	if target == "" {
		target = string(action.Type)
	}
	fmt.Fprintf(r.Out, "%s %s\n", r.actionTag(string(action.Type)), target)
}

func (r *Renderer) StreamActionOutput(action core.Action, chunk core.ActionOutputChunk) {
	if r.JSON {
		return
	}
	text := strings.TrimRight(chunk.Text, "\n")
	if strings.TrimSpace(text) == "" {
		return
	}
	label := "Output"
	lineColor := ansiGray
	opened := &r.streamStdout
	if chunk.Stream == core.ActionOutputStderr {
		label = "Stderr"
		lineColor = ansiRed
		opened = &r.streamStderr
	}
	if !*opened {
		fmt.Fprintf(r.Out, "%s:\n", r.label(label))
		*opened = true
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fmt.Fprintf(r.Out, "  %s %s\n", r.outputPrefix(lineColor), r.outputLine(line, lineColor))
	}
}

func (r *Renderer) ApprovalPrompt(action core.Action, report core.RiskReport) {
	if r.JSON {
		return
	}
	fmt.Fprintf(r.Out, "\n%s:\n", r.heading("Approval needed"))
	target := action.Command
	if target == "" {
		target = action.Path
	}
	if target == "" {
		target = action.Query
	}
	if target == "" {
		target = action.Title
	}
	fmt.Fprintf(r.Out, "%s %s\n", r.actionTag(string(action.Type)), target)
	fmt.Fprintf(r.Out, "  %s: %s | %s: %t | %s: %t | %s: %t\n",
		r.label("Risk"), r.riskLevel(report.Level),
		r.label("Needs sudo"), report.NeedsSudo,
		r.label("Touches system files"), report.TouchesSystemFiles,
		r.label("Rollback available"), report.RollbackAvailable)
	if action.Reason != "" {
		fmt.Fprintf(r.Out, "  %s: %s\n", r.label("Why"), action.Reason)
	}
	if action.Type == core.ActionEditFile && action.PatchUnifiedDiff != "" {
		fmt.Fprintf(r.Out, "  %s:\n", r.label("Diff"))
		for _, line := range strings.Split(strings.TrimSpace(action.PatchUnifiedDiff), "\n") {
			fmt.Fprintf(r.Out, "    %s\n", r.formatDiffLine(line))
		}
	}
	if action.Type == core.ActionWriteFile {
		fmt.Fprintf(r.Out, "  %s: %d bytes\n", r.label("Content"), len(action.Content))
		if strings.TrimSpace(action.FileMode) != "" {
			fmt.Fprintf(r.Out, "  %s: %s\n", r.label("Mode"), action.FileMode)
		}
	}
}

func (r *Renderer) Result(result core.ActionResult) {
	if r.JSON {
		_ = r.encode(result)
		return
	}
	streamed := r.streamingActive && (r.streamStdout || r.streamStderr)
	r.streamingActive = false
	r.streamStdout = false
	r.streamStderr = false
	status := "ok"
	if result.Error != "" {
		status = "error"
	}
	if result.Skipped {
		status = "skipped"
	}
	fmt.Fprintf(r.Out, "\n%s %s\n", r.resultTag(status), result.Action.Title)
	if result.Summary != "" {
		fmt.Fprintf(r.Out, "%s: %s\n", r.label("Summary"), result.Summary)
	}
	if result.Stdout != "" && !streamed {
		r.outputBlock("Output", result.Stdout, ansiGray)
	}
	if result.Stderr != "" && !streamed {
		r.outputBlock("Stderr", result.Stderr, ansiRed)
	}
	if result.Error != "" {
		fmt.Fprintf(r.Out, "%s: %s\n", r.label("Error"), strings.TrimSpace(result.Error))
	}
	if result.PatchID != "" {
		fmt.Fprintf(r.Out, "%s: %s\n", r.label("Patch ID"), result.PatchID)
	}
	if result.CheckpointID != "" {
		fmt.Fprintf(r.Out, "%s: %s\n", r.label("Checkpoint ID"), result.CheckpointID)
	}
}

func (r *Renderer) Narrate(event core.NarrativeEvent) {}

func (r *Renderer) BeginThinking(label string) {}

func (r *Renderer) EndThinking() {}

func (r *Renderer) SetInteraction(mode core.InteractionMode) {}

func (r *Renderer) SetApproval(mode core.ApprovalMode) {}

func (r *Renderer) SetModelContext(provider, model string, options []string) {}

func (r *Renderer) SetOpsSummary(summary string) {}

func (r *Renderer) SetContextUsage(used, max int) {}

func (r *Renderer) SetSecretVisibility(visible bool) { r.secretVisible = visible }

func (r *Renderer) SecretVisibility() string {
	if r.secretVisible {
		return "visible"
	}
	return "hidden"
}

func (r *Renderer) ClearScreen() {}

func (r *Renderer) Sessions(records []sessions.Record) error {
	if r.JSON {
		return r.encode(records)
	}
	for _, record := range records {
		fmt.Fprintf(r.Out, "%s  %s  %s\n", record.ID, record.StartedAt.Format("2006-01-02 15:04:05"), record.Summary)
	}
	return nil
}

func (r *Renderer) Patches(records []patches.Record) error {
	if r.JSON {
		return r.encode(records)
	}
	for _, record := range records {
		fmt.Fprintf(r.Out, "%s  %s  %s\n", record.ID, record.CreatedAt.Format("2006-01-02 15:04:05"), record.Path)
	}
	return nil
}

func (r *Renderer) Checkpoints(records []checkpoints.Record) error {
	if r.JSON {
		return r.encode(records)
	}
	for _, record := range records {
		fmt.Fprintf(r.Out, "%s  %s  files=%d  %s\n", record.ID, record.CreatedAt.Format("2006-01-02 15:04:05"), len(record.Files), record.Reason)
	}
	return nil
}

func (r *Renderer) PromptChoice() (string, error) {
	fmt.Fprintf(r.Out, "\n%s:\n", r.heading("Choose"))
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("1."), "Approve all")
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("2."), "Approve step by step")
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("3."), "Show commands only")
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("4."), "Cancel")
	return r.readLine(r.prompt("> "))
}

func (r *Renderer) PromptApprovalChoice(current core.RiskLevel) (core.ApprovalDecision, error) {
	if !current.Valid() {
		current = core.RiskMedium
	}
	if file := r.rawIn; file != nil && term.IsTerminal(int(file.Fd())) {
		return r.readApprovalChoiceRaw(file, current)
	}
	fmt.Fprintf(r.Out, "\n%s:\n", r.heading("Choose"))
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("1."), "Allow once")
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("2."), "Always allow on this machine")
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("3."), fmt.Sprintf("Auto-accept (<=%s)", current))
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("4."), "Deny once")
	fmt.Fprintf(r.Out, "%s %s\n", r.accent("5."), "Cancel")
	line, err := r.readLine(r.prompt("> "))
	if err != nil {
		return core.ApprovalDecision{}, err
	}
	return parseApprovalChoice(line, current), nil
}

func (r *Renderer) CollectUserInput(action core.Action) (core.ActionResult, error) {
	result := core.ActionResult{
		Action:      action,
		Approved:    true,
		InputKind:   action.InputKind,
		FieldKey:    action.FieldKey,
		IsSensitive: action.InputKind == core.InputSecret,
	}

	if !r.JSON {
		fmt.Fprintf(r.Out, "\n%s:\n", r.heading("Input needed"))
		label := strings.TrimSpace(firstNonEmpty(action.Prompt, action.Title, action.Reason))
		if label != "" {
			fmt.Fprintf(r.Out, "%s: %s\n", r.label("Prompt"), label)
		}
		if action.Reason != "" && action.Reason != action.Prompt {
			fmt.Fprintf(r.Out, "%s: %s\n", r.label("Why"), action.Reason)
		}
		if action.Clarification != "" {
			fmt.Fprintf(r.Out, "%s: %s\n", r.label("Note"), action.Clarification)
		}
		if action.DestinationHint != "" {
			fmt.Fprintf(r.Out, "%s: %s\n", r.label("Next"), action.DestinationHint)
		}
		if action.Placeholder != "" && action.InputKind != core.InputSecret {
			fmt.Fprintf(r.Out, "%s: %s\n", r.label("Example"), action.Placeholder)
		}
		fmt.Fprintf(r.Out, "%s:\n", r.label("Options"))
		fmt.Fprintf(r.Out, "  %s %s\n", r.accent("Enter"), "submit typed input, or skip if blank")
		fmt.Fprintf(r.Out, "  %s %s\n", r.accent("/"), "ask a follow-up or add clarification")
	}

	input, mode, err := r.readUserInputAction(action)
	if err != nil {
		return core.ActionResult{}, err
	}
	result.ResponseMode = mode
	result.InputValue = input
	switch mode {
	case core.InputResponseSkipped:
		result.Skipped = true
		result.Summary = "user skipped input"
	case core.InputResponseFollowUp:
		result.Summary = "user added follow-up clarification"
	default:
		if action.InputKind == core.InputSecret {
			result.Summary = "user provided secret input"
		} else if action.InputKind == core.InputConfirm && strings.EqualFold(strings.TrimSpace(input), "yes") {
			result.Summary = "user confirmed"
		} else {
			result.Summary = "user provided input"
		}
	}
	return result, nil
}

func (r *Renderer) Confirm(label string, double bool) (bool, error) {
	prompt := fmt.Sprintf("Run %s? [y/N] ", label)
	if double {
		prompt = fmt.Sprintf("High risk action. Type YES to run %s: ", label)
	}
	answer, err := r.readLine(prompt)
	if err != nil {
		return false, err
	}
	answer = strings.TrimSpace(answer)
	if double {
		return answer == "YES", nil
	}
	return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"), nil
}

func (r *Renderer) ReadPrompt(prefix string) (string, error) {
	return r.readLine(prefix)
}

func (r *Renderer) Message(text string) {
	fmt.Fprintln(r.Out, text)
}

func (r *Renderer) MessageJSON(v any) error {
	return r.encode(v)
}

func (r *Renderer) encode(v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(r.Out, string(data))
	return err
}

func (r *Renderer) readLine(prefix string) (string, error) {
	// If we have a raw terminal, use the interactive line editor so the user
	// always sees what they are typing even for long inputs.
	if r.rawIn != nil && term.IsTerminal(int(r.rawIn.Fd())) {
		return r.readLineRaw(prefix)
	}
	// Fallback for piped / non-terminal input.
	fmt.Fprint(r.Out, prefix)
	line, err := r.In.ReadString('\n')
	if err != nil {
		if err == io.EOF && line != "" {
			return strings.TrimSpace(line), nil
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// readLineRaw is a simple raw-mode line editor. It handles:
//   - Printable characters inserted at the cursor
//   - Backspace and Delete
//   - Left/Right arrow keys and Home/End
//   - Enter to submit, Ctrl-C / Ctrl-D to abort
//
// After every key-press it repaints the line and scrolls a terminal-width
// window right so the cursor is always visible.
func (r *Renderer) readLineRaw(prefix string) (string, error) {
	oldState, err := term.MakeRaw(int(r.rawIn.Fd()))
	if err != nil {
		// If we can't go raw, fall back to buffered reader.
		fmt.Fprint(r.Out, prefix)
		line, rerr := r.In.ReadString('\n')
		if rerr != nil && rerr != io.EOF {
			return "", rerr
		}
		return strings.TrimSpace(line), nil
	}
	defer term.Restore(int(r.rawIn.Fd()), oldState)

	width, _, werr := term.GetSize(int(r.rawIn.Fd()))
	if werr != nil || width <= 0 {
		width = 80
	}

	buf := []rune{}
	cursor := 0 // logical cursor position inside buf

	// repaint redraws the whole input line, keeping the cursor visible.
	repaint := func() {
		prefixRunes := []rune(prefix)
		availWidth := width - len(prefixRunes) - 1
		if availWidth < 10 {
			availWidth = 10
		}

		// Determine the scroll offset so cursor is always visible.
		scrollStart := 0
		if cursor > availWidth {
			scrollStart = cursor - availWidth
		}
		visible := buf
		if scrollStart < len(visible) {
			visible = visible[scrollStart:]
		} else {
			visible = nil
		}
		if len(visible) > availWidth+1 {
			visible = visible[:availWidth+1]
		}

		// \r moves to column 0, \033[K clears to end of line.
		fmt.Fprintf(r.Out, "\r\033[K%s%s", prefix, string(visible))

		// Move cursor to the right position within the visible slice.
		visibleCursor := cursor - scrollStart
		if visibleCursor < 0 {
			visibleCursor = 0
		}
		// Position = prefix width + visibleCursor; we are currently at end of
		// the visible slice, so move left by (len(visible) - visibleCursor).
		moveLeft := len(visible) - visibleCursor
		if moveLeft > 0 {
			fmt.Fprintf(r.Out, "\033[%dD", moveLeft)
		}
	}

	repaint()

	for {
		b := make([]byte, 1)
		_, readErr := r.rawIn.Read(b)
		if readErr != nil {
			fmt.Fprintln(r.Out)
			return string(buf), readErr
		}

		switch b[0] {
		case '\r', '\n':
			// Submit
			fmt.Fprintln(r.Out)
			return strings.TrimSpace(string(buf)), nil

		case 3: // Ctrl-C
			fmt.Fprintln(r.Out)
			return "", fmt.Errorf("interrupted")

		case 4: // Ctrl-D (EOF when buffer is empty)
			if len(buf) == 0 {
				fmt.Fprintln(r.Out)
				return "", io.EOF
			}

		case 127, 8: // Backspace / Ctrl-H
			if cursor > 0 {
				buf = append(buf[:cursor-1], buf[cursor:]...)
				cursor--
			}

		case 27: // Escape sequence
			// Try to read two more bytes for arrow-key sequences.
			esc := make([]byte, 2)
			r.rawIn.Read(esc) //nolint:errcheck
			if esc[0] == '[' {
				switch esc[1] {
				case 'D': // Left arrow
					if cursor > 0 {
						cursor--
					}
				case 'C': // Right arrow
					if cursor < len(buf) {
						cursor++
					}
				case 'H': // Home
					cursor = 0
				case 'F': // End
					cursor = len(buf)
				case '3': // Delete key (\033[3~)
					// Consume the trailing '~'
					tr := make([]byte, 1)
					r.rawIn.Read(tr) //nolint:errcheck
					if cursor < len(buf) {
						buf = append(buf[:cursor], buf[cursor+1:]...)
					}
				}
			}

		default:
			if b[0] >= 32 { // printable ASCII
				// Insert at cursor position.
				buf = append(buf, 0)
				copy(buf[cursor+1:], buf[cursor:])
				buf[cursor] = rune(b[0])
				cursor++
			}
		}

		repaint()
	}
}

func (r *Renderer) readUserInputAction(action core.Action) (string, core.InputResponseMode, error) {
	for {
		if action.InputKind == core.InputSecret {
			value, err := r.readSecretLine(r.prompt("> "))
			if err != nil {
				return "", "", err
			}
			if value == "" {
				return "", core.InputResponseSkipped, nil
			}
			if value == "/" || value == "?" {
				followUp, err := r.readLine(r.prompt("clarify> "))
				if err != nil {
					return "", "", err
				}
				return followUp, core.InputResponseFollowUp, nil
			}
			return value, core.InputResponseSubmitted, nil
		}

		value, err := r.readLine(r.prompt("> "))
		if err != nil {
			return "", "", err
		}
		if value == "/" || value == "?" {
			followUp, err := r.readLine(r.prompt("clarify> "))
			if err != nil {
				return "", "", err
			}
			return followUp, core.InputResponseFollowUp, nil
		}
		if strings.TrimSpace(value) == "" {
			return "", core.InputResponseSkipped, nil
		}
		if action.InputKind == core.InputConfirm {
			if strings.EqualFold(value, "y") || strings.EqualFold(value, "yes") {
				return "yes", core.InputResponseSubmitted, nil
			}
			return value, core.InputResponseFollowUp, nil
		}
		return value, core.InputResponseSubmitted, nil
	}
}

func (r *Renderer) readSecretLine(prefix string) (string, error) {
	if !r.secretVisible && r.rawIn != nil && term.IsTerminal(int(r.rawIn.Fd())) {
		fmt.Fprint(r.Out, prefix)
		line, err := term.ReadPassword(int(r.rawIn.Fd()))
		fmt.Fprintln(r.Out)
		return string(line), err
	}
	return r.readLine(prefix)
}

func parseApprovalChoice(line string, current core.RiskLevel) core.ApprovalDecision {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return core.ApprovalDecision{Kind: core.ApprovalDecisionCancel}
	}
	switch fields[0] {
	case "1":
		return core.ApprovalDecision{Kind: core.ApprovalDecisionAllowOnce}
	case "2":
		return core.ApprovalDecision{Kind: core.ApprovalDecisionAllowAlways}
	case "3":
		level := current
		if len(fields) > 1 {
			switch strings.ToUpper(fields[1]) {
			case string(core.RiskLow):
				level = core.RiskLow
			case string(core.RiskMedium):
				level = core.RiskMedium
			case string(core.RiskHigh):
				level = core.RiskHigh
			}
		}
		if !level.Valid() {
			level = core.RiskMedium
		}
		return core.ApprovalDecision{Kind: core.ApprovalDecisionAutoAccept, AutoAcceptThrough: level}
	case "4":
		return core.ApprovalDecision{Kind: core.ApprovalDecisionDenyOnce}
	default:
		return core.ApprovalDecision{Kind: core.ApprovalDecisionCancel}
	}
}

func (r *Renderer) readApprovalChoiceRaw(inFile *os.File, current core.RiskLevel) (core.ApprovalDecision, error) {
	oldState, err := term.MakeRaw(int(inFile.Fd()))
	if err != nil {
		return core.ApprovalDecision{}, err
	}
	defer term.Restore(int(inFile.Fd()), oldState)

	selected := 0
	level := current
	for {
		r.drawApprovalChoice(selected, level)
		key, err := r.readApprovalKey()
		if err != nil {
			return core.ApprovalDecision{}, err
		}
		switch key.Kind {
		case approvalKeyUp:
			selected = (selected + 4) % 5
		case approvalKeyDown:
			selected = (selected + 1) % 5
		case approvalKeyTab:
			if selected == 2 {
				level = cycleRiskLevel(level, 1)
			}
		case approvalKeyShiftTab:
			if selected == 2 {
				level = cycleRiskLevel(level, -1)
			}
		case approvalKeyEnter:
			switch selected {
			case 0:
				return core.ApprovalDecision{Kind: core.ApprovalDecisionAllowOnce}, nil
			case 1:
				return core.ApprovalDecision{Kind: core.ApprovalDecisionAllowAlways}, nil
			case 2:
				return core.ApprovalDecision{Kind: core.ApprovalDecisionAutoAccept, AutoAcceptThrough: level}, nil
			case 3:
				return core.ApprovalDecision{Kind: core.ApprovalDecisionDenyOnce}, nil
			default:
				return core.ApprovalDecision{Kind: core.ApprovalDecisionCancel}, nil
			}
		case approvalKeyEscape:
			return core.ApprovalDecision{Kind: core.ApprovalDecisionCancel}, nil
		}
	}
}

func (r *Renderer) drawApprovalChoice(selected int, level core.RiskLevel) {
	options := approvalDecisionOptions(level)
	fmt.Fprintf(r.Out, "\r\033[J\n%s:\n", r.heading("Choose"))
	for idx, option := range options {
		prefix := "  "
		if idx == selected {
			prefix = "> "
		}
		fmt.Fprintf(r.Out, "%s%s %s\n", prefix, r.accent(fmt.Sprintf("%d.", idx+1)), option)
	}
}

func approvalDecisionOptions(level core.RiskLevel) []string {
	return []string{
		"Allow once",
		"Always allow on this machine",
		fmt.Sprintf("Auto-accept (<=%s)  Tab to change", level),
		"Deny once",
		"Cancel",
	}
}

func approvalDecisionLines(level core.RiskLevel, selected int) []string {
	options := approvalDecisionOptions(level)
	lines := make([]string, 0, len(options))
	for idx, option := range options {
		prefix := "  "
		if idx == selected {
			prefix = "> "
		}
		lines = append(lines, fmt.Sprintf("%s%d. %s", prefix, idx+1, option))
	}
	return lines
}

func cycleRiskLevel(level core.RiskLevel, delta int) core.RiskLevel {
	levels := []core.RiskLevel{core.RiskLow, core.RiskMedium, core.RiskHigh}
	index := 1
	for i, candidate := range levels {
		if candidate == level {
			index = i
			break
		}
	}
	index = (index + delta + len(levels)) % len(levels)
	return levels[index]
}

func cycleOptionalRiskLevel(level core.RiskLevel, enabled bool, delta int) core.RiskLevel {
	levels := []core.RiskLevel{"", core.RiskLow, core.RiskMedium, core.RiskHigh}
	index := 0
	if enabled && level.Valid() {
		for i, candidate := range levels {
			if candidate == level {
				index = i
				break
			}
		}
	}
	index = (index + delta + len(levels)) % len(levels)
	return levels[index]
}

func (r *Renderer) readApprovalKey() (approvalKey, error) {
	b, err := r.In.ReadByte()
	if err != nil {
		return approvalKey{}, err
	}
	switch b {
	case '\r', '\n':
		return approvalKey{Kind: approvalKeyEnter}, nil
	case '\t':
		return approvalKey{Kind: approvalKeyTab}, nil
	case 27:
		next, ok := r.readApprovalEscByte()
		if !ok {
			return approvalKey{Kind: approvalKeyEscape}, nil
		}
		if next == '[' {
			code, ok := r.readApprovalEscByte()
			if !ok {
				return approvalKey{Kind: approvalKeyEscape}, nil
			}
			switch code {
			case 'A':
				return approvalKey{Kind: approvalKeyUp}, nil
			case 'B':
				return approvalKey{Kind: approvalKeyDown}, nil
			case 'Z':
				return approvalKey{Kind: approvalKeyShiftTab}, nil
			}
		}
		return approvalKey{Kind: approvalKeyEscape}, nil
	default:
		return approvalKey{Kind: approvalKeyUnknown}, nil
	}
}

func (r *Renderer) readApprovalEscByte() (byte, bool) {
	for i := 0; i < 25; i++ {
		if r.In.Buffered() > 0 {
			b, err := r.In.ReadByte()
			if err == nil {
				return b, true
			}
			return 0, false
		}
		time.Sleep(time.Millisecond)
	}
	return 0, false
}

func (r *Renderer) formatDiffLine(line string) string {
	if !r.Color {
		return line
	}
	switch {
	case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		return colorize(line, ansiBold)
	case strings.HasPrefix(line, "@@"):
		return colorize(line, ansiCyan)
	case strings.HasPrefix(line, "+"):
		return colorize(line, ansiGreen)
	case strings.HasPrefix(line, "-"):
		return colorize(line, ansiRed)
	default:
		return line
	}
}

func (r *Renderer) outputBlock(title, body, lineColor string) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	fmt.Fprintf(r.Out, "%s:\n", r.label(title))
	for _, line := range strings.Split(body, "\n") {
		fmt.Fprintf(r.Out, "  %s %s\n", r.outputPrefix(lineColor), r.outputLine(line, lineColor))
	}
}

func (r *Renderer) heading(text string) string {
	return r.style(text, ansiBold, ansiCyan)
}

func (r *Renderer) label(text string) string {
	return r.style(text, ansiBold)
}

func (r *Renderer) accent(text string) string {
	return r.style(text, ansiCyan)
}

func (r *Renderer) prompt(text string) string {
	return r.style(text, ansiBold, ansiCyan)
}

func (r *Renderer) actionTag(text string) string {
	return r.style("["+text+"]", ansiBold, ansiBlue)
}

func (r *Renderer) resultTag(status string) string {
	code := ansiBlue
	switch status {
	case "ok":
		code = ansiGreen
	case "error":
		code = ansiRed
	case "skipped":
		code = ansiYellow
	}
	return r.style("["+status+"]", ansiBold, code)
}

func (r *Renderer) riskLevel(level core.RiskLevel) string {
	code := ansiBlue
	switch level {
	case core.RiskLow:
		code = ansiGreen
	case core.RiskMedium:
		code = ansiYellow
	case core.RiskHigh:
		code = ansiRed
	}
	return r.style(string(level), ansiBold, code)
}

func (r *Renderer) outputPrefix(lineColor string) string {
	return r.style("│", ansiBold, lineColor)
}

func (r *Renderer) outputLine(text, lineColor string) string {
	return r.style(text, lineColor)
}

func (r *Renderer) style(text string, codes ...string) string {
	if !r.Color {
		return text
	}
	return strings.Join(codes, "") + text + ansiReset
}

func shouldUseColor(out io.Writer, jsonOutput bool, colorMode string) bool {
	switch strings.TrimSpace(strings.ToLower(colorMode)) {
	case "always":
		return !jsonOutput
	case "never":
		return false
	}
	if forceColorEnabled() {
		return !jsonOutput
	}
	if jsonOutput || os.Getenv("NO_COLOR") != "" {
		return false
	}
	if termEnv := strings.TrimSpace(os.Getenv("TERM")); termEnv == "" || termEnv == "dumb" {
		return false
	}
	file, ok := out.(*os.File)
	if ok && term.IsTerminal(int(file.Fd())) {
		return true
	}
	return term.IsTerminal(int(os.Stdout.Fd())) || term.IsTerminal(int(os.Stderr.Fd()))
}

func shouldUseAgentColor(out io.Writer, colorMode string) bool {
	switch strings.TrimSpace(strings.ToLower(colorMode)) {
	case "always":
		return true
	case "never":
		return false
	}
	if forceColorEnabled() {
		return true
	}
	if termEnv := strings.TrimSpace(os.Getenv("TERM")); termEnv == "dumb" {
		return false
	}
	return true
}

func colorize(value, code string) string {
	return code + value + ansiReset
}

func forceColorEnabled() bool {
	for _, key := range []string{"CLICOLOR_FORCE", "FORCE_COLOR"} {
		value := strings.TrimSpace(os.Getenv(key))
		if value != "" && value != "0" {
			return true
		}
	}
	return false
}

const (
	ansiReset   = "\033[0m"
	ansiBold    = "\033[1m"
	ansiBlack   = "\033[30m"
	ansiRed     = "\033[31m"
	ansiGreen   = "\033[32m"
	ansiYellow  = "\033[33m"
	ansiBlue    = "\033[34m"
	ansiGray    = "\033[90m"
	ansiCyan    = "\033[36m"
	ansiBgWhite = "\033[47m"
	ansiBgGreen = "\033[42m"
	ansiBgCyan  = "\033[46m"
	ansiBgGray  = "\033[100m"
	ansiWhite   = "\033[97m"
)
