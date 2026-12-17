package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

var (
	bootLogPoll = 2 * time.Second
	bootLogWait = 2 * time.Minute
)

type bootLog struct {
	Asked bool         `json:"asked"`
	Log   *bootLogRead `json:"log"`
}

type bootLogRead struct {
	Read     string           `json:"read"`
	Error    string           `json:"error"`
	Sections []bootLogSection `json:"sections"`
}

type bootLogSection struct {
	Name  string   `json:"name"`
	Lines []string `json:"lines"`
	Error string   `json:"error"`
}

func (o *clusterOptions) bootLogCommand() *cobra.Command {
	var refresh bool
	wait := bootLogWait
	cmd := &cobra.Command{
		Use:   "boot-log NAME MACHINE",
		Short: "Show a machine's boot log, as the controller last read it",
		Long: `Show a machine's boot log: what a node that never joined says about why. The controller reads it
through the VM's guest agent or its Talos API. --refresh asks it to read the log again and waits for it.`,
		Args: argsSay(cobra.ExactArgs(2), "give the cluster's name and the machine's"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			path, err := o.clusterPath(ctx, args[0])
			if err != nil {
				return err
			}
			path += "/machines/" + url.PathEscape(args[1]) + "/boot-log"
			if refresh {
				if _, err = o.call(ctx, http.MethodPost, path, nil); err != nil {
					return err
				}
			}
			var log *bootLog
			if refresh {
				log, err = o.awaitBootLog(ctx, path, wait)
			} else {
				log, err = o.readBootLog(ctx, path)
			}
			if err != nil {
				return err
			}
			return printBootLog(cmd.OutOrStdout(), args[1], log)
		},
	}
	cmd.Flags().BoolVar(&refresh, "refresh", false, "ask the controller to read the log again and wait for it")
	cmd.Flags().DurationVar(&wait, "timeout", bootLogWait, "with --refresh, how long to wait for the controller before failing")
	return cmd
}

func (o *clusterOptions) readBootLog(ctx context.Context, path string) (*bootLog, error) {
	body, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var log bootLog
	if err = json.Unmarshal(body, &log); err != nil {
		return nil, fmt.Errorf("reading the boot log: %w", err)
	}
	return &log, nil
}

func (o *clusterOptions) awaitBootLog(ctx context.Context, path string, wait time.Duration) (*bootLog, error) {
	deadline := time.Now().Add(wait)
	for {
		log, err := o.readBootLog(ctx, path)
		if err != nil || !log.Asked {
			return log, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the controller did not read the boot log within %s. It may still, so run it again or give a longer --timeout", wait)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for the boot log: %w", ctx.Err())
		case <-time.After(bootLogPoll):
		}
	}
}

func printBootLog(out io.Writer, machine string, log *bootLog) error {
	if log.Log == nil {
		_, _ = fmt.Fprintf(out, "no boot log of %s read yet: give --refresh to ask for it\n", machine)
		return nil
	}
	_, _ = fmt.Fprintf(out, "Boot log of %s, read %s\n", machine, log.Log.Read)
	if log.Log.Error != "" {
		_, _ = fmt.Fprintf(out, "could not be read: %s\n", log.Log.Error)
	}
	for _, s := range log.Log.Sections {
		_, _ = fmt.Fprintf(out, "--- %s\n", s.Name)
		if s.Error != "" {
			_, _ = fmt.Fprintf(out, "could not be read: %s\n", s.Error)
		}
		for _, l := range s.Lines {
			_, _ = fmt.Fprintln(out, l)
		}
	}
	return nil
}
