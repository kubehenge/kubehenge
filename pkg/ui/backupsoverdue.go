package ui

import (
	"fmt"
	"time"

	"github.com/robfig/cron/v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const sectionBackups = "backups"

func backupsAttention(schedule *unstructured.Unstructured, backups []backupView, now time.Time) []attentionView {
	finished, completed := lastOwnBackups(backups)
	var out []attentionView
	if a, ok := lastBackupFailed(finished); ok {
		out = append(out, a)
	}
	if a, ok := backupsOverdue(schedule, completed, now); ok {
		out = append(out, a)
	}
	return out
}

func lastOwnBackups(backups []backupView) (*backupView, *backupView) {
	var finished, completed *backupView
	for i := range backups {
		b := &backups[i]
		if b.From != "" || !provisioner.OwnBackupLocation(b.location) || provisioner.SecondBackupLocation(b.location) || b.Started == nil {
			continue
		}
		if veleroFinished(b.Phase) && (finished == nil || b.Started.After(*finished.Started)) {
			finished = b
		}
		if b.Phase == veleroCompleted && (completed == nil || b.Started.After(*completed.Started)) {
			completed = b
		}
	}
	return finished, completed
}

func lastBackupFailed(finished *backupView) (attentionView, bool) {
	if finished == nil {
		return attentionView{}, false
	}
	switch finished.Phase {
	case stateFailed, veleroInvalid:
		return attentionView{
			Severity: severityError, Section: sectionBackups, What: "Last backup failed",
			Message: sentenceOf(saidWhy(finished.Failure, finished.Refused), "Velero's log of backup "+finished.Name+" says why."), Since: *finished.Started,
		}, true
	case veleroPartiallyFailed:
		return attentionView{
			Severity: severityWarning, Section: sectionBackups, What: "Last backup partly failed",
			Message: fmt.Sprintf("Backup %s has %s.", finished.Name, counted(finished.Errors, "error")), Since: *finished.Started,
		}, true
	}
	return attentionView{}, false
}

func backupsOverdue(schedule *unstructured.Unstructured, completed *backupView, now time.Time) (attentionView, bool) {
	if schedule == nil {
		return attentionView{}, false
	}
	spec, _, _ := unstructured.NestedString(schedule.Object, "spec", "schedule")
	runs, err := cron.ParseStandard(spec)
	if err != nil {
		return attentionView{}, false
	}
	since := schedule.GetCreationTimestamp().Time
	message := "No backup has completed yet."
	if completed != nil {
		since = *completed.Started
		message = "None has completed since " + since.UTC().Format("2006-01-02 15:04") + " UTC."
	}
	if since.IsZero() || runs.Next(runs.Next(since)).After(now) {
		return attentionView{}, false
	}
	return attentionView{Severity: severityWarning, Section: sectionBackups, What: "Backups overdue", Message: message, Since: since}, true
}

func counted(n int64, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

func sentenceOf(said, fallback string) string {
	if said == "" {
		return fallback
	}
	if last := said[len(said)-1]; last != '.' && last != '!' && last != '?' {
		said += "."
	}
	return said
}
