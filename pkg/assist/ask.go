package assist

// Option is one answer a question offers.
type Option struct {
	Value string `json:"value"`
	Means string `json:"means"`
}

// Question is what the person has to decide before a call changes anything. It is an error.
type Question struct { //nolint:errname // a question is what the caller gets back, not a fault
	// Argument is where the answer goes, such as "answers.backup" or "version".
	Argument string   `json:"argument"`
	Question string   `json:"question"`
	Options  []Option `json:"options,omitempty"`
}

func (q *Question) Error() string { return q.Question }

// The answers the server itself reads.
const (
	AnswerBackup     = "backup"
	AnswerLastBackup = "last_backup"
	AnswerAskedAgain = "asked_again"
	BackupTakeFirst  = "take_first"
	BackUpFirst      = "back_up_first"
)
