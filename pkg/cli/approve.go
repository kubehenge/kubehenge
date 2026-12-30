package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

// assistantRequest is a request as the interface shows it to a person.
type assistantRequest struct {
	assist.Request

	Title   string         `json:"title"`
	Confirm string         `json:"confirm"`
	Input   []assist.Input `json:"input"`
	// CannotApprove is why the signed-in user may not approve, empty when they may.
	CannotApprove string `json:"cannotApprove"`
	// Once is a new API token, answered this one time.
	Once string `json:"once"`
}

type requestThing struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type requestPreview struct {
	Lost     []requestThing   `json:"lost"`
	Touched  []requestThing   `json:"touched"`
	Kept     []requestThing   `json:"kept"`
	Changes  []requestChange  `json:"changes"`
	Warnings []requestWarning `json:"warnings"`
	Effect   string           `json:"effect"`
	Replaced int              `json:"replaced"`
}

// machines says what a change does to a cluster's machines, empty where the preview does not.
func (p *requestPreview) machines() string {
	which := map[string]string{controlPlaneName: "control planes", workersName: workersName, "all": "machines"}[p.Effect]
	switch {
	case p.Effect == noneName:
		return "Replaces none"
	case p.Effect == "scales":
		return "Adds or removes"
	case which == "":
		return ""
	case p.Replaced > 0:
		return fmt.Sprintf("Replaces %d %s one by one", p.Replaced, which)
	}
	return "Replaces " + which + " one by one"
}

type requestChange struct {
	Name string `json:"name"`
	Old  string `json:"old"`
	New  string `json:"new"`
}

type requestWarning struct {
	Text string `json:"text"`
}

type approveOptions struct {
	note           string
	refuse, backUp bool
}

func newApproveCommand() *cobra.Command {
	o := &approveOptions{}
	cmd := &cobra.Command{
		Use:   "approve ID",
		Short: "Approve or refuse a change an assistant asks for",
		Long: `Show a change an assistant asks for and approve or refuse it, as its page at /approvals/ID does.
A deletion asks for the name to be typed, and a change that takes secrets asks for each.`,
		Example: `  kubehenge approve 4f2c
  kubehenge approve 4f2c --back-up
  kubehenge approve 4f2c --refuse --note "Not before Friday"`,
		Args: argsSay(cobra.ExactArgs(1), "give the request's id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := openInterface(cmd.Context())
			if err != nil {
				return err
			}
			return o.decide(cmd, c, "/api/assistants/requests/"+url.PathEscape(args[0]))
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.refuse, "refuse", false, "refuse the change")
	f.BoolVar(&o.backUp, "back-up", false, "back up first, or with --back-up=false not")
	f.StringVar(&o.note, "note", "", "a note for the assistant")
	cmd.MarkFlagsMutuallyExclusive("refuse", "back-up")
	return cmd
}

func (o *approveOptions) decide(cmd *cobra.Command, c *interfaceClient, path string) error {
	var q assistantRequest
	if _, err := c.call(cmd.Context(), http.MethodGet, path, nil, &q); err != nil {
		return err
	}
	if err := printRequest(cmd, &q); err != nil {
		return err
	}
	if q.State != assist.Waiting && q.State != assist.Delayed {
		if q.By != "" {
			return fmt.Errorf("this request is %s, by %s: nothing changed", q.Standing(), q.By)
		}
		return fmt.Errorf("this request is %s: nothing changed", q.Standing())
	}
	if o.refuse {
		var after assistantRequest
		if _, err := c.call(cmd.Context(), http.MethodPost, path+"/refuse", map[string]any{"confirm": "", "note": o.note}, &after); err != nil {
			return err
		}
		if after.Loses {
			return say(cmd, "Cancelled")
		}
		return say(cmd, "Refused")
	}
	if q.CannotApprove != "" {
		return fmt.Errorf("%s. It still waits", strings.TrimSuffix(q.CannotApprove, "."))
	}
	body, err := o.approval(cmd, &q)
	if err != nil {
		return err
	}
	var after assistantRequest
	if _, err := c.call(cmd.Context(), http.MethodPost, path+"/approve", body, &after); err != nil {
		return err
	}
	return outcome(cmd, c, path, q.Digest, &after)
}

// approval asks for what only the approver enters, and is the body that approves.
func (o *approveOptions) approval(cmd *cobra.Command, q *assistantRequest) (map[string]any, error) {
	body := map[string]any{"confirm": "", "note": o.note, "digest": q.Digest}
	if cmd.Flags().Changed("back-up") {
		switch {
		case o.backUp:
			body["answers"] = map[string]string{assist.AnswerBackup: assist.BackupTakeFirst}
		case q.Answers[assist.AnswerBackup] == assist.BackupTakeFirst:
			body["answers"] = map[string]string{assist.AnswerBackup: noneName}
		}
	}
	in := bufio.NewReader(cmd.InOrStdin())
	if q.Confirm != "" {
		typed, err := ask(cmd, in, "Type "+q.Confirm+" to approve: ")
		if err != nil || typed != q.Confirm {
			return nil, fmt.Errorf("%q was not typed: nothing changed", q.Confirm)
		}
		body["confirm"] = typed
	}
	secrets := map[string]string{}
	for _, name := range q.Secrets {
		optional := mayStayEmpty(q.Action, name, secrets)
		question := "Enter " + name + ": "
		if optional {
			question = "Enter " + name + " (optional): "
		}
		value, err := askSecret(cmd, in, question)
		if err != nil || value == "" && !optional {
			return nil, fmt.Errorf("%s was not entered: nothing changed", name)
		}
		if value != "" {
			secrets[name] = value
		}
	}
	if len(secrets) > 0 {
		body["secrets"] = secrets
	}
	return body, nil
}

// mayStayEmpty says whether the interface takes the request without this secret.
func mayStayEmpty(action, name string, entered map[string]string) bool {
	// A new cluster's backups may wait for their key.
	keyLater := action == "create_cluster" && entered["backup.accessKeyID"] == ""
	return name == "proxy.password" || keyLater && strings.HasPrefix(name, "backup.")
}

func ask(cmd *cobra.Command, in *bufio.Reader, question string) (string, error) {
	if _, err := fmt.Fprint(cmd.ErrOrStderr(), question); err != nil {
		return "", fmt.Errorf("asking: %w", err)
	}
	line, err := in.ReadString('\n')
	if errors.Is(err, io.EOF) && line != "" {
		err = nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the answer: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// askSecret is ask without showing what a terminal is given.
func askSecret(cmd *cobra.Command, in *bufio.Reader, question string) (string, error) {
	f, ok := cmd.InOrStdin().(*os.File)
	if !ok || !isTerminal(f) {
		return ask(cmd, in, question)
	}
	if _, err := fmt.Fprint(cmd.ErrOrStderr(), question); err != nil {
		return "", fmt.Errorf("asking: %w", err)
	}
	raw, err := term.ReadPassword(f.Fd())
	_, _ = fmt.Fprintln(cmd.ErrOrStderr())
	if err != nil {
		return "", fmt.Errorf("reading the answer: %w", err)
	}
	return string(raw), nil
}

// outcome follows an approved request while it runs, and says how it ended.
func outcome(cmd *cobra.Command, c *interfaceClient, path, digest string, q *assistantRequest) error {
	if q.State == assist.Waiting && q.Digest != digest {
		return errors.New("what this does has changed: nothing ran. Run the command again")
	}
	if q.Once != "" {
		if err := say(cmd, "New API token, shown once: "+q.Once); err != nil {
			return err
		}
	}
	if err := untilActed(cmd.Context(), c, path, q); err != nil {
		return err
	}
	switch q.State {
	case assist.Failed, assist.Unknown, assist.Cancelled, assist.Outdated:
		return fmt.Errorf("%s: %s", q.State, q.Outcome)
	case assist.Waiting:
		return say(cmd, "Still waiting: "+q.Held)
	case assist.Acting, assist.Delayed, assist.Done, assist.Refused, assist.Withdrawn:
	}
	if q.Outcome != "" {
		return say(cmd, string(q.State)+": "+q.Outcome)
	}
	return say(cmd, string(q.State))
}

func untilActed(ctx context.Context, c *interfaceClient, path string, q *assistantRequest) error {
	for q.State == assist.Acting {
		var now assistantRequest
		if _, err := c.call(ctx, http.MethodGet, path+"?wait=true", nil, &now); err != nil {
			return err
		}
		*q = now
	}
	return nil
}

func printRequest(cmd *cobra.Command, q *assistantRequest) error {
	var p requestPreview
	if len(q.Preview) > 0 {
		if err := json.Unmarshal(q.Preview, &p); err != nil {
			return fmt.Errorf("the interface's answer: %w", err)
		}
	}
	title := q.Title
	if len(q.Clusters) > 0 {
		title += " on " + strings.Join(q.Clusters, ", ")
	}
	lines := []string{title, fmt.Sprintf("%s, for %s: %s", q.Assistant, q.Person, q.Standing())}
	words := "No reason given"
	if q.Reason != "" {
		words = "The assistant's words: " + q.Reason
	}
	lines = append(lines, words)
	if q.Held != "" {
		lines = append(lines, q.Held)
	}
	for _, name := range slices.Sorted(maps.Keys(q.Answers)) {
		lines = append(lines, "Answer "+name+": "+q.Answers[name])
	}
	things := func(title string, all []requestThing) {
		for _, t := range all {
			lines = append(lines, title+": "+t.Kind+" "+t.Name)
		}
	}
	things("Lost", p.Lost)
	if m := p.machines(); m != "" {
		lines = append(lines, "Machines: "+m)
	}
	for _, ch := range p.Changes {
		lines = append(lines, fmt.Sprintf("Change: %s %s to %s", ch.Name, orNone(ch.Old), orNone(ch.New)))
	}
	for _, w := range p.Warnings {
		lines = append(lines, "Warning: "+w.Text)
	}
	things("Affects", slices.DeleteFunc(p.Touched, func(t requestThing) bool { return slices.Contains(p.Lost, t) }))
	things("Kept", p.Kept)
	for _, i := range q.Input {
		value := i.Value
		if i.Hidden {
			value = "Hidden"
		}
		lines = append(lines, "Input "+i.Field+": "+value)
	}
	for _, line := range lines {
		if err := say(cmd, line); err != nil {
			return err
		}
	}
	return nil
}
