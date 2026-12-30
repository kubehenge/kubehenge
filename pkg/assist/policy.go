package assist

import (
	"cmp"
	"slices"
	"time"
)

// Verdict is what becomes of a call.
type Verdict string

// The verdicts.
const (
	Run    Verdict = "run"
	Wait   Verdict = "approval"
	Delay  Verdict = "delay"
	Refuse Verdict = "refuse"
)

// Code says why. It is stable from the first release on.
type Code string

// The codes.
const (
	CodeAllowed        Code = "allowed"
	CodeNeedsApproval  Code = "needs_approval"
	CodeAllowedBanned  Code = "allowed_forbidden"
	CodeWarning        Code = "warning"
	CodeSecret         Code = "needs_secret"
	CodeDelayed        Code = "delayed"
	CodeNoGrant        Code = "no_grant"
	CodeGrantEnded     Code = "grant_ended"
	CodeUnknownAction  Code = "unknown_action"
	CodeSwitchOff      Code = "switch_off"
	CodeReadOnly       Code = "read_only"
	CodeUnreadableCall Code = "unreadable"
)

// ReadOnlyAnnotation marks a Cluster that assistants only read.
const ReadOnlyAnnotation = "kubehenge.dev/assistants-read-only"

// ReadOnly is on with any value of the annotation but "false", so that a typo errs on the safe side.
func ReadOnly(annotations map[string]string) bool {
	value, marked := annotations[ReadOnlyAnnotation]
	return marked && value != "false"
}

// LossDelay is how long an allowed change that loses something waits.
const LossDelay = 15 * time.Minute

// Facts are what an action's preview found.
type Facts struct {
	// Loses is a cluster, machine, volume, backup or snapshot going, or a backup setting cut.
	// Replacing one worker does not count.
	Loses bool
	// Warning is an upgrade finding a person has to accept, or empty.
	Warning string
	// NeedsSecret is a change that takes a secret, which only a person enters.
	NeedsSecret bool
	// Clusters are the clusters touched, as namespace/name.
	Clusters []string
}

// Call is everything a decision rests on. A nil field that the decision needs refuses the call.
type Call struct {
	Grant  *Grant
	Action string
	Facts  *Facts
	// ReadOnly holds the clusters marked read only, empty when there are none.
	ReadOnly map[string]bool
	// NoAllowed is an administrator's ban on "allowed".
	NoAllowed *bool
	Now       time.Time
}

// Decision is the answer of Decide.
type Decision struct {
	Verdict Verdict
	Code    Code
	Reason  string
	// Action is the further action of a call that stops it, empty when the call's own does.
	Action string
}

func actionNamed(name string) (*Action, bool) {
	i := slices.IndexFunc(Actions, func(a Action) bool { return a.Name == name })
	if i < 0 {
		return nil, false
	}
	return &Actions[i], true
}

func validState(a *Action, state State) bool {
	if a.Category == Read || a.Category == Logs || a.Category == Secrets {
		return state == Off || state == On
	}
	return state == Off || state == Approval || state == Allowed
}

// loses says whether a tool's own effect is a loss. One healthy worker's replacement is not.
func loses(a *Action) bool { return a.Effect == Loses && a.Name != ActionReplace }

// State is a switch as it is set.
func (g *Grant) State(name string) State { return cmp.Or(g.Switches[name], Off) }

func refuse(code Code, reason string) Decision {
	return Decision{Verdict: Refuse, Code: code, Reason: reason}
}

func wait(code Code, reason string) Decision {
	return Decision{Verdict: Wait, Code: code, Reason: reason}
}

// Decide is the one policy for every call.
func Decide(c *Call) Decision {
	g := c.Grant
	switch {
	case g == nil:
		return refuse(CodeNoGrant, "No grant")
	case c.Now.IsZero() || g.Made != ByKey && g.Made != ByOAuth:
		return refuse(CodeUnreadableCall, "Grant unreadable")
	case !g.Ends.IsZero() && !c.Now.Before(g.Ends):
		return refuse(CodeGrantEnded, "Grant ended")
	}
	a, ok := actionNamed(c.Action)
	if !ok {
		return refuse(CodeUnknownAction, "Unknown action")
	}
	if a.Name == ActionChangeAccess {
		return wait(CodeNeedsApproval, "Needs approval")
	}
	if !a.Switch {
		return Decision{Verdict: Run, Code: CodeAllowed, Reason: "Always on"}
	}
	state := cmp.Or(g.Switches[a.Name], Off)
	if !validState(a, state) {
		return refuse(CodeUnreadableCall, "Switch unreadable")
	}
	if state == Off {
		return refuse(CodeSwitchOff, "Switched off")
	}
	if a.Effect == Reads {
		return Decision{Verdict: Run, Code: CodeAllowed, Reason: "On"}
	}
	if c.Facts == nil || c.ReadOnly == nil {
		return refuse(CodeUnreadableCall, "Preview or read-only marks unreadable")
	}
	for _, cluster := range c.Facts.Clusters {
		switch {
		case !c.ReadOnly[cluster]:
		case a.Category == Platform:
			return wait(CodeReadOnly, "Read only for assistants: "+cluster)
		default:
			return refuse(CodeReadOnly, cluster+" is read only for assistants")
		}
	}
	switch state {
	case On:
		return Decision{Verdict: Run, Code: CodeAllowed, Reason: "On"}
	case Approval:
		return wait(CodeNeedsApproval, "Needs approval")
	case Allowed:
		return decideAllowed(c, a)
	case Off:
	}
	return refuse(CodeUnreadableCall, "Switch unreadable")
}

func decideAllowed(c *Call, a *Action) Decision {
	switch {
	case c.NoAllowed == nil:
		return refuse(CodeUnreadableCall, "Administrator's setting unreadable")
	case *c.NoAllowed:
		return wait(CodeAllowedBanned, "An administrator has every assistant ask first")
	case c.Facts.NeedsSecret:
		return wait(CodeSecret, "Needs a secret")
	case c.Facts.Warning != "":
		return wait(CodeWarning, c.Facts.Warning)
	case !c.Facts.Loses && !loses(a):
		return Decision{Verdict: Run, Code: CodeAllowed, Reason: "Allowed"}
	case c.Grant.Loss == LossAsk:
		return wait(CodeNeedsApproval, "Needs approval")
	case c.Grant.Loss == LossNow:
		return Decision{Verdict: Run, Code: CodeAllowed, Reason: "Allowed"}
	}
	return Decision{Verdict: Delay, Code: CodeDelayed, Reason: "Waits 15 minutes"}
}
