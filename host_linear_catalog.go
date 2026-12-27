package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const linearNotePrefix = "inbox/linear/"

type linearRef struct {
	ID string `json:"id"`
}

type linearInitiative struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	URL    string     `json:"url"`
	Parent *linearRef `json:"parentInitiative"`
	Lead   *linearRef `json:"leadTeam"`
}

type linearTeam struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	Key    string     `json:"key"`
	Parent *linearRef `json:"parent"`
}

type linearProject struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	URL         string      `json:"url"`
	Teams       []linearRef `json:"teams"`
	Initiatives []linearRef `json:"initiatives"`
}

type linearIssue struct {
	ID         string     `json:"id"`
	Identifier string     `json:"identifier"`
	Title      string     `json:"title"`
	URL        string     `json:"url"`
	Team       *linearRef `json:"team"`
	Project    *linearRef `json:"project"`
	State      struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"state"`
	Assignee *struct {
		Name string `json:"name"`
	} `json:"assignee"`
	Note       string     `json:"note,omitempty"`
	Workstream string     `json:"workstream,omitempty"`
	Ready      *ReadyTask `json:"ready,omitempty"`
}

type linearSourceIssue struct {
	linearIssue
	Description string `json:"description"`
}

type linearCatalog struct {
	SyncedAt            time.Time          `json:"syncedAt"`
	Initiatives         []linearInitiative `json:"initiatives"`
	Projects            []linearProject    `json:"projects"`
	Teams               []linearTeam       `json:"teams"`
	Issues              []linearIssue      `json:"issues"`
	backlogTeams        []string
	backlogDescriptions map[string]string
}

type linearPage[T any] struct {
	Nodes    []T
	PageInfo struct {
		HasNextPage bool
		EndCursor   string
	}
}

// The SDK's generated list operations omit issue projects and truncate
// project relationships. Select and paginate those connections directly.
func linearConnection[T any](ctx context.Context, h hostHTTP, key, query string, vars map[string]any) ([]T, error) {
	nodes := []T{}
	var after any
	seen := map[string]bool{}
	for {
		page, err := readLinearPage[T](ctx, h, key, query, vars, after)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, page.Nodes...)
		if !page.PageInfo.HasNextPage {
			return nodes, nil
		}
		cursor := page.PageInfo.EndCursor
		if cursor == "" || seen[cursor] {
			return nil, errors.New("Linear did not advance the cursor")
		}
		seen[cursor], after = true, cursor
	}
}

func readLinearPage[T any](ctx context.Context, h hostHTTP, key, query string, vars map[string]any, after any) (linearPage[T], error) {
	var none linearPage[T]
	variables := map[string]any{"after": after}
	for k, v := range vars {
		variables[k] = v
	}
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return none, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.linear.app/graphql", bytes.NewReader(body))
	if err != nil {
		return none, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", key)
	resp, err := h.client.Do(req)
	if err != nil {
		return none, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return none, fmt.Errorf("Linear GraphQL HTTP %d", resp.StatusCode)
	}
	var result struct {
		Errors []json.RawMessage
		Data   struct {
			Connection *linearPage[T]
			Project    *struct{ Connection *linearPage[T] }
		}
	}
	const maxBody = 8 << 20
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return none, err
	}
	if len(payload) > maxBody {
		return none, errors.New("Linear GraphQL response exceeds 8 MiB")
	}
	if err := json.Unmarshal(payload, &result); err != nil {
		return none, errors.New("invalid Linear GraphQL response")
	}
	if len(result.Errors) != 0 {
		return none, errors.New("Linear reported GraphQL errors")
	}
	connection := result.Data.Connection
	if result.Data.Project != nil {
		connection = result.Data.Project.Connection
	}
	if connection == nil {
		return none, errors.New("Linear returned no connection")
	}
	return *connection, nil
}

const linearIssuesQuery = `query FabIssues($after: String, $filter: IssueFilter!, $archived: Boolean!) {
	connection: issues(first: 50, after: $after, filter: $filter, includeArchived: $archived) {
		nodes { id identifier title url description state { name type } assignee { name } team { id } project { id } }
		pageInfo { hasNextPage endCursor }
	}
}`

func readLinearIssues(ctx context.Context, h hostHTTP, key string, filter any, archived bool) ([]linearSourceIssue, error) {
	items, err := linearConnection[linearSourceIssue](ctx, h, key, linearIssuesQuery, map[string]any{"filter": filter, "archived": archived})
	if err != nil {
		return nil, fmt.Errorf("list Linear issues: %w", err)
	}
	for i := range items {
		item := &items[i]
		item.ID = strings.ToLower(item.ID)
		if item.ID == "" || strings.Contains(item.ID, "/") || ValidPath(linearNotePrefix+item.ID) != nil {
			return nil, errors.New("Linear returned an invalid issue ID")
		}
		if item.URL = sourceLink(item.URL, "linear.app"); item.URL == "" {
			return nil, errors.New("Linear returned an invalid issue URL")
		}
	}
	return items, nil
}

const linearInitiativesQuery = `query FabInitiatives($after: String) {
	connection: initiatives(first: 50, after: $after) {
		nodes { id name url parentInitiative { id } leadTeam { id } }
		pageInfo { hasNextPage endCursor }
	}
}`

const linearTeamsQuery = `query FabTeams($after: String) {
	connection: teams(first: 50, after: $after) {
		nodes { id name key parent { id } }
		pageInfo { hasNextPage endCursor }
	}
}`

const linearProjectsQuery = `query FabProjects($after: String) {
	connection: projects(first: 50, after: $after) {
		nodes { id name url teams(first: 20) { nodes { id } pageInfo { hasNextPage endCursor } } }
		pageInfo { hasNextPage endCursor }
	}
}`

const linearProjectTeamsQuery = `query FabProjectTeams($id: String!, $after: String) {
	project(id: $id) {
		connection: teams(first: 50, after: $after) { nodes { id } pageInfo { hasNextPage endCursor } }
	}
}`

const linearInitiativeProjectsQuery = `query FabInitiativeProjects($after: String) {
	connection: initiativeToProjects(first: 50, after: $after) {
		nodes { initiative { id } project { id } }
		pageInfo { hasNextPage endCursor }
	}
}`

func (h hostHTTP) refreshLinearCatalog(ctx context.Context, r *Runner, cfg LinearConfig, eligible []linearSourceIssue) error {
	key := cfg.APIKey
	initiatives, err := linearConnection[linearInitiative](ctx, h, key, linearInitiativesQuery, nil)
	if err != nil {
		return fmt.Errorf("list Linear initiatives: %w", err)
	}
	for i := range initiatives {
		initiatives[i].URL = sourceLink(initiatives[i].URL, "linear.app")
	}
	teams, err := linearConnection[linearTeam](ctx, h, key, linearTeamsQuery, nil)
	if err != nil {
		return fmt.Errorf("list Linear teams: %w", err)
	}
	projects, err := h.linearProjects(ctx, key)
	if err != nil {
		return err
	}
	paths, err := r.Store.linearPaths(ctx)
	if err != nil {
		return err
	}
	issues := make([]linearIssue, 0, len(eligible))
	found := make(map[string]int, len(eligible))
	for _, item := range eligible {
		found[item.ID] = len(issues)
		issues = append(issues, item.linearIssue)
	}
	backlogTeams := slices.Clone(cfg.BacklogTeams)
	for i, team := range backlogTeams {
		backlogTeams[i] = strings.ToUpper(team)
	}
	backlog := map[string]string{}
	if len(backlogTeams) > 0 {
		filter := map[string]any{
			"team":  map[string]any{"key": map[string]any{"in": backlogTeams}},
			"state": map[string]any{"type": map[string]string{"eq": "backlog"}},
		}
		items, err := readLinearIssues(ctx, h, key, filter, false)
		if err != nil {
			return fmt.Errorf("review Linear backlog: %w", err)
		}
		for _, item := range items {
			if i, exists := found[item.ID]; exists {
				issues[i] = item.linearIssue
			} else {
				found[item.ID] = len(issues)
				issues = append(issues, item.linearIssue)
			}
			backlog[item.ID] = item.Description
		}
	}
	var linked []string
	for id, path := range paths {
		if _, exists := found[id]; path.Workstream && !exists {
			linked = append(linked, id)
		}
	}
	for batch := range slices.Chunk(linked, 50) {
		filter := map[string]map[string][]string{"id": {"in": batch}}
		items, err := readLinearIssues(ctx, h, key, filter, true)
		if err != nil {
			return err
		}
		for _, item := range items {
			issues = append(issues, item.linearIssue)
		}
	}
	slices.SortFunc(issues, func(a, b linearIssue) int { return strings.Compare(a.Identifier, b.Identifier) })
	r.linearCatalog.Store(&linearCatalog{
		SyncedAt: time.Now().UTC(), Initiatives: initiatives, Projects: projects, Teams: teams, Issues: issues,
		backlogTeams: backlogTeams, backlogDescriptions: backlog,
	})
	return nil
}

func (h hostHTTP) linearProjects(ctx context.Context, key string) ([]linearProject, error) {
	rows, err := linearConnection[struct {
		ID, Name, URL string
		Teams         linearPage[linearRef]
	}](ctx, h, key, linearProjectsQuery, nil)
	if err != nil {
		return nil, fmt.Errorf("list Linear projects: %w", err)
	}
	links, err := linearConnection[struct{ Initiative, Project linearRef }](ctx, h, key, linearInitiativeProjectsQuery, nil)
	if err != nil {
		return nil, fmt.Errorf("list Linear initiative projects: %w", err)
	}
	initiatives := map[string][]linearRef{}
	for _, link := range links {
		if link.Initiative.ID != "" && link.Project.ID != "" {
			initiatives[link.Project.ID] = append(initiatives[link.Project.ID], link.Initiative)
		}
	}
	projects := make([]linearProject, 0, len(rows))
	for _, row := range rows {
		teams := row.Teams.Nodes
		if row.Teams.PageInfo.HasNextPage {
			teams, err = linearConnection[linearRef](ctx, h, key, linearProjectTeamsQuery, map[string]any{"id": row.ID})
			if err != nil {
				return nil, fmt.Errorf("list Linear project teams: %w", err)
			}
		}
		projects = append(projects, linearProject{
			row.ID, row.Name, sourceLink(row.URL, "linear.app"),
			append([]linearRef{}, teams...), append([]linearRef{}, initiatives[row.ID]...),
		})
	}
	return projects, nil
}

type linearPath struct {
	Path       string
	Workstream bool
}

// Follow Fab moves using the original, stable Linear issue receipt.
func (s *Store) linearPaths(ctx context.Context) (map[string]linearPath, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.id, COALESCE(f.id, i.id), w.id IS NOT NULL
		FROM intake_receipts i LEFT JOIN former_paths f ON f.old = i.id
		LEFT JOIN workstreams w ON w.id = COALESCE(f.id, i.id)
		WHERE i.id GLOB 'inbox/linear/*'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]linearPath{}
	for rows.Next() {
		var id string
		var path linearPath
		if err := rows.Scan(&id, &path.Path, &path.Workstream); err != nil {
			return nil, err
		}
		out[strings.TrimPrefix(id, linearNotePrefix)] = path
	}
	return out, rows.Err()
}

func (s *server) getLinearCatalog(w http.ResponseWriter, r *http.Request) {
	snapshot := s.r.linearCatalog.Load()
	if snapshot == nil || snapshot.SyncedAt.IsZero() {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": snapshot != nil, "catalog": nil})
		return
	}
	ctx := r.Context()
	paths, err := s.st.linearPaths(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	index, err := s.st.NoteIndex(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	tasks := map[string]ReadyTask{}
	for _, task := range index.ReadyTasks("") {
		tasks[task.ID] = task
	}
	out := *snapshot
	out.Issues = slices.Clone(snapshot.Issues)
	for i := range out.Issues {
		issue := &out.Issues[i]
		path := paths[issue.ID]
		if _, exists := index.Notes[path.Path]; exists {
			issue.Note = path.Path
		}
		if path.Workstream {
			issue.Workstream = path.Path
		} else if task, ready := tasks[path.Path]; ready {
			issue.Ready = &task
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "catalog": out})
}

func (s *server) getLinearBacklog(w http.ResponseWriter, r *http.Request) {
	snapshot := s.r.linearCatalog.Load()
	if snapshot == nil || snapshot.SyncedAt.IsZero() {
		httpError(w, http.StatusServiceUnavailable, errors.New("Linear catalog is not synced"))
		return
	}
	query := r.URL.Query()
	team := strings.ToUpper(strings.TrimSpace(query.Get("team")))
	if !slices.Contains(snapshot.backlogTeams, team) {
		httpError(w, http.StatusBadRequest, fmt.Errorf("select a configured Linear backlog team (%s)", strings.Join(snapshot.backlogTeams, ", ")))
		return
	}
	offset, err := strconv.Atoi(query.Get("offset"))
	if query.Has("offset") && (err != nil || offset < 0) {
		httpError(w, http.StatusBadRequest, errors.New("offset must be a nonnegative integer"))
		return
	}
	identifier := strings.TrimSpace(query.Get("issue"))
	unassigned := query.Get("unassigned") == "1"
	page := []linearIssue{}
	total := 0
	const pageSize = 20
	teamID := ""
	for _, entry := range snapshot.Teams {
		if entry.Key == team {
			teamID = entry.ID
			break
		}
	}
	for _, issue := range snapshot.Issues {
		description, ok := snapshot.backlogDescriptions[issue.ID]
		if !ok || issue.Team == nil || teamID == "" || issue.Team.ID != teamID {
			continue
		}
		if identifier != "" {
			if strings.EqualFold(issue.Identifier, identifier) {
				writeJSON(w, http.StatusOK, map[string]any{"issue": issue, "description": description})
				return
			}
			continue
		}
		if unassigned && issue.Assignee != nil {
			continue
		}
		if total >= offset && len(page) < pageSize {
			page = append(page, issue)
		}
		total++
	}
	if identifier != "" {
		httpError(w, http.StatusNotFound, ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"issues": page, "total": total, "more": total-offset > len(page)})
}
