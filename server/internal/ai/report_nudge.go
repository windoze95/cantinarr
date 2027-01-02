package ai

import "regexp"

const reportProblemTool = "report_problem"

// reportClaim matches an answer that says something was reported or passed on,
// in the languages people commonly chat in. It only decides whether to ask the
// model about it, so matching too much costs one unseen leg and missing one
// leaves the answer as it was.
var reportClaim = regexp.MustCompile(`(?i)\b(?:reported|noted|logged|flagged|submitted|filed|notified|forwarded|` +
	`passed (?:it|this|that) (?:on|along)|let the admin\w* know|` +
	`gemeld|gerapporteerd|genoteerd|geregistreerd|doorgegeven|doorgestuurd|ingediend|` +
	`signal[ée]|rapport[ée]|transmis|weitergegeben|weitergeleitet|notiert|reportado|notificado)|` +
	`报告|上报|反馈|举报`)

// reportNudge is the one-time, server-injected message that asks the model to
// make its own claim true.
const reportNudge = "System reminder: your answer told the user that a problem was reported or passed on, but you did not call report_problem for it, so nothing was reported. If the user described a problem with a title, call report_problem now with what they said; if it answers NOT REPORTED, tell the user in their language that it was not reported after all and why. If that problem was already reported earlier in this conversation, or your answer claimed no report, reply with the single word: done."

// reportWatch guards one promise to requesters: a report the assistant says it
// made exists. Smaller models sometimes answer a complaint with "I reported it"
// without calling the tool, and the person then waits for a fix nobody knows
// about.
type reportWatch struct {
	// offered is set when this chat's instructions offer reporting: never for
	// an administrator, and for nobody while reporting is off.
	offered  bool
	reported bool
	nudged   bool
}

// observe records the outcome report_problem returned.
func (w *reportWatch) observe(structured any) {
	if fields, ok := structured.(map[string]any); ok && fields["reported"] == true {
		w.reported = true
	}
}

// owes reports whether finalText claims a report this turn did not make.
func (w *reportWatch) owes(finalText string) bool {
	return w.offered && !w.reported && !w.nudged && reportClaim.MatchString(finalText)
}

// nudge returns the reminder and holds back later text. The user has already
// read that the report was made, so a successful call needs no more words; only
// a report that then fails must be corrected on screen.
func (w *reportWatch) nudge(cb *StreamCallbacks) string {
	w.nudged = true
	onText, onToolStart := cb.OnText, cb.OnToolStart
	tried, shown := false, false
	cb.OnToolStart = func(name, label string) {
		tried = tried || name == reportProblemTool
		if onToolStart != nil {
			onToolStart(name, label)
		}
	}
	cb.OnText = func(text string) {
		if onText == nil || !tried || w.reported {
			return
		}
		if !shown {
			shown = true
			text = "\n\n" + text
		}
		onText(text)
	}
	return reportNudge
}
