package assist

type Option struct {
	Value string `json:"value"`
	Means string `json:"means"`
}

type Question struct { //nolint:errname // a question is what the caller gets back, not a fault
	Argument string   `json:"argument"`
	Question string   `json:"question"`
	Options  []Option `json:"options,omitempty"`
}

func (q *Question) Error() string { return q.Question }

const (
	AnswerBackup     = "backup"
	AnswerLastBackup = "last_backup"
	AnswerAskedAgain = "asked_again"
	BackupTakeFirst  = "take_first"
	BackUpFirst      = "back_up_first"

	ArgumentRefusedPods = "acceptRefusedPods"
)
