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
	APIKey string `toml:"api_key"`
	Teams  []string
	Label  string
}

func (cfg LinearConfig) validate() error {
	if cfg.APIKey == "" && (len(cfg.Teams) != 0 || cfg.Label != "") {
		return errors.New("Linear requires api_key")
	}
	if len(cfg.Teams) != 0 && strings.TrimSpace(cfg.Label) == "" {
		return errors.New("Linear team intake requires a label for team work eligible for Fab")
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
	first := int64(50)
	var after *string
	for {
		page, err := client.IssuesFiltered(ctx, &first, after, filter)
		if err != nil {
			return fmt.Errorf("list Linear issues: %w", err)
		}
		for _, item := range page.Nodes {
			if item == nil || item.ID == "" || strings.Contains(item.ID, "/") {
				return errors.New("Linear returned an invalid issue ID")
			}
			id := "inbox/linear/" + strings.ToLower(item.ID)
			title := strings.Join(strings.Fields(item.Identifier+" "+item.Title), " ")
			source := sourceLink(item.URL, "linear.app")
			if source == "" {
				return errors.New("Linear returned an invalid issue URL")
			}
			body := title + "\n\nLinear issue: " + source
			if item.Description != nil && strings.TrimSpace(*item.Description) != "" {
				body += "\n\n" + quotedSource(*item.Description)
			}
			if err := r.submitIntake(ctx, NoteInput{ID: id, Kind: "TASK", Text: body, Labels: []string{"linear-intake"}}); err != nil {
				return fmt.Errorf("import Linear task: %w", err)
			}
		}
		info := page.PageInfo
		if !info.HasNextPage {
			return nil
		}
		if info.EndCursor == nil || *info.EndCursor == "" || (after != nil && *info.EndCursor == *after) {
			return errors.New("Linear did not advance the cursor")
		}
		after = info.EndCursor
	}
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
