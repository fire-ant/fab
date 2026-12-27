package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	linear "github.com/chainguard-sandbox/go-linear/v2/pkg/linear"
)

type LinearConfig struct {
	APIKey       string `toml:"api_key"`
	Teams        []string
	Label        string
	BacklogTeams []string `toml:"backlog_teams"`
}

func (cfg LinearConfig) validate() error {
	if cfg.APIKey == "" && (len(cfg.Teams) != 0 || cfg.Label != "" || len(cfg.BacklogTeams) != 0) {
		return errors.New("Linear requires api_key")
	}
	if len(cfg.Teams) != 0 && strings.TrimSpace(cfg.Label) == "" {
		return errors.New("Linear team intake requires a label for team work eligible for Fab")
	}
	for _, team := range cfg.BacklogTeams {
		if team == "" || strings.TrimSpace(team) != team {
			return errors.New("Linear backlog_teams must contain nonempty team keys")
		}
	}
	return nil
}

func (h hostHTTP) pollLinear(ctx context.Context, r *Runner, cfg LinearConfig) error {
	httpClient := *h.client
	client, err := linear.NewClient(cfg.APIKey, linear.WithHTTPClient(&httpClient), linear.WithMaxBodySize(8<<20))
	if err != nil {
		return err
	}
	defer client.Close()
	viewer, err := client.Viewer(ctx)
	if err != nil {
		return fmt.Errorf("identify Linear viewer: %w", err)
	}
	if viewer.ID == "" {
		return errors.New("Linear did not return a viewer")
	}
	filter, err := linearIntakeFilter(viewer.ID, cfg)
	if err != nil {
		return err
	}
	issues, err := readLinearIssues(ctx, h, cfg.APIKey, filter, false)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		body := strings.Join(strings.Fields(issue.Identifier+" "+issue.Title), " ") + "\n\nLinear issue: " + issue.URL
		if strings.TrimSpace(issue.Description) != "" {
			body += "\n\n" + quotedSource(issue.Description)
		}
		if err := r.submitIntake(ctx, NoteInput{ID: linearNotePrefix + issue.ID, Kind: "TASK", Text: body, Labels: []string{"linear-intake"}}); err != nil {
			return fmt.Errorf("import Linear task: %w", err)
		}
	}
	return h.refreshLinearCatalog(ctx, r, cfg, issues)
}

func linearIntakeFilter(viewerID string, cfg LinearConfig) (*linear.IssueFilter, error) {
	filter := &linear.IssueFilter{
		State: &linear.WorkflowStateFilter{Type: &linear.StringComparator{In: []string{"unstarted", "started"}}},
		Or:    []*linear.IssueFilter{{Assignee: &linear.NullableUserFilter{ID: &linear.IDComparator{Eq: &viewerID}}}},
	}
	if len(cfg.Teams) > 0 {
		team := new(linear.IssueFilter)
		// This SDK version exposes IssueFilter, but not its team and label subfilters.
		scope, err := json.Marshal(map[string]map[string]linear.StringComparator{
			"team":   {"key": {In: cfg.Teams}},
			"labels": {"name": {Eq: &cfg.Label}},
		})
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(scope, team); err != nil {
			return nil, err
		}
		filter.Or = append(filter.Or, team)
	}
	return filter, nil
}
