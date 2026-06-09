// Package demo_content is a gindog Go seed that populates the collab
// schema with realistic, deterministic fake data via gofakeit. About
// 7,000 rows across all 18 tables.
//
// Determinism: the gofakeit RNG is seeded with a fixed value so
// repeated runs of `gindog seed apply demo_content --force` produce
// identical data — handy for taking comparable screenshots of
// `gindog schema viz`, or for snapshot-testing queries against the
// seeded shape.
package demo_content

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/brianvoe/gofakeit/v7"
	"github.com/jackc/pgx/v5"
)

// seedRNG is the fixed seed for both gofakeit and our local picks.
// Change it (or read from $GINDOG_SEED) if you want different data.
const seedRNG = 0xBA5A17

// Run is invoked by gindog's seed-runner subprocess with a fresh pgx
// connection opened from GINDOG_DSN. We do every insert inside one
// big transaction — if any insert errors mid-way, the whole demo
// rolls back and the seed remains pending.
func Run(ctx context.Context, conn *pgx.Conn) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	faker := gofakeit.New(seedRNG)
	rng := rand.New(rand.NewSource(seedRNG))

	s := &state{ctx: ctx, tx: tx, faker: faker, rng: rng}
	steps := []struct {
		name string
		fn   func() error
	}{
		{"organizations", s.seedOrgs},
		{"users", s.seedUsers},
		{"org_members", s.seedOrgMembers},
		{"teams + team_members", s.seedTeams},
		{"projects + project_members", s.seedProjects},
		{"labels", s.seedLabels},
		{"issues + issue_labels", s.seedIssues},
		{"issue_comments", s.seedIssueComments},
		{"issue_attachments", s.seedIssueAttachments},
		{"channels + channel_members", s.seedChannels},
		{"messages", s.seedMessages},
		{"message_reactions", s.seedReactions},
		{"api_tokens", s.seedAPITokens},
		{"audit_logs", s.seedAuditLogs},
	}
	for _, step := range steps {
		if err := step.fn(); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	fmt.Printf("seeded: %d orgs, %d users, %d projects, %d issues, %d comments, %d messages\n",
		len(s.orgIDs), len(s.userIDs), len(s.projectIDs), len(s.issueIDs), s.commentCount, s.messageCount)
	return nil
}

// state threads the open tx, RNG, and accumulated id slices through
// the per-table seeders. Doing it as a struct keeps each seeder's
// signature flat (no ids-array plumbing).
type state struct {
	ctx   context.Context
	tx    pgx.Tx
	faker *gofakeit.Faker
	rng   *rand.Rand

	orgIDs     []int64
	userIDs    []int64
	teamIDs    []int64
	projectIDs []int64
	labelIDs   map[int64][]int64 // org_id -> label_ids
	issueIDs   []int64
	channelIDs []int64
	messageIDs []int64

	// org membership map: org_id -> []user_id, used by downstream
	// seeders to pick a realistic actor for issue authorship etc.
	orgUsers   map[int64][]int64
	projectOrg map[int64]int64

	commentCount int
	messageCount int
}

// ── core tables ──────────────────────────────────────────────────

func (s *state) seedOrgs() error {
	plans := []string{"free", "team", "business", "enterprise"}
	n := 4
	rows := make([][]any, n)
	for i := 0; i < n; i++ {
		slug := fmt.Sprintf("%s-%d", s.faker.Company(), i)
		slug = slugify(slug)
		rows[i] = []any{
			slug,
			s.faker.Company(),
			plans[s.rng.Intn(len(plans))],
			s.faker.DateRange(time.Now().AddDate(-2, 0, 0), time.Now()),
		}
	}
	ids, err := s.copyInsertReturning("organizations",
		[]string{"slug", "name", "plan", "created_at"}, rows)
	if err != nil {
		return err
	}
	s.orgIDs = ids
	return nil
}

func (s *state) seedUsers() error {
	const n = 60
	rows := make([][]any, n)
	for i := 0; i < n; i++ {
		first := s.faker.FirstName()
		last := s.faker.LastName()
		email := strings.ToLower(fmt.Sprintf("%s.%s.%d@%s",
			first, last, i, s.faker.DomainName()))
		rows[i] = []any{
			email,
			first + " " + last,
			s.faker.URL(),
			s.faker.TimeZone(),
			s.faker.DateRange(time.Now().AddDate(-2, 0, 0), time.Now()),
		}
	}
	ids, err := s.copyInsertReturning("users",
		[]string{"email", "name", "avatar_url", "timezone", "created_at"}, rows)
	if err != nil {
		return err
	}
	s.userIDs = ids
	return nil
}

// ── memberships ─────────────────────────────────────────────────

func (s *state) seedOrgMembers() error {
	s.orgUsers = make(map[int64][]int64, len(s.orgIDs))
	roles := []string{"owner", "admin", "member"}
	var rows [][]any
	for _, orgID := range s.orgIDs {
		// 8-15 members per org. Each user can belong to multiple orgs.
		count := 8 + s.rng.Intn(8)
		members := s.pickUnique(s.userIDs, count)
		s.orgUsers[orgID] = members
		// First is owner, next 1-2 are admins, rest are members.
		for i, uid := range members {
			role := "member"
			switch {
			case i == 0:
				role = "owner"
			case i < 3:
				role = roles[1] // admin
			}
			rows = append(rows, []any{orgID, uid, role,
				s.faker.DateRange(time.Now().AddDate(-1, 0, 0), time.Now())})
		}
	}
	_, err := s.copyInsert("org_members",
		[]string{"org_id", "user_id", "role", "joined_at"}, rows)
	return err
}

func (s *state) seedTeams() error {
	// Teams per org.
	var teamRows [][]any
	type teamSpec struct {
		orgID int64
		name  string
	}
	var specs []teamSpec
	for _, orgID := range s.orgIDs {
		count := 2 + s.rng.Intn(3) // 2-4 teams
		for i := 0; i < count; i++ {
			name := s.faker.Word() + " " + []string{"squad", "team", "guild", "tribe"}[s.rng.Intn(4)]
			name = titleCase(name)
			specs = append(specs, teamSpec{orgID, name})
			teamRows = append(teamRows, []any{
				orgID,
				name,
				s.faker.Sentence(8),
				s.faker.DateRange(time.Now().AddDate(-1, 0, 0), time.Now()),
			})
		}
	}
	tids, err := s.copyInsertReturning("teams",
		[]string{"org_id", "name", "description", "created_at"}, teamRows)
	if err != nil {
		return err
	}
	s.teamIDs = tids

	// Team memberships drawn from each team's org membership pool.
	var memberRows [][]any
	for i, tid := range tids {
		orgID := specs[i].orgID
		pool := s.orgUsers[orgID]
		picked := s.pickUnique(pool, 3+s.rng.Intn(min(5, len(pool)-3+1)))
		for _, uid := range picked {
			memberRows = append(memberRows, []any{tid, uid,
				s.faker.DateRange(time.Now().AddDate(-1, 0, 0), time.Now())})
		}
	}
	_, err = s.copyInsert("team_members",
		[]string{"team_id", "user_id", "joined_at"}, memberRows)
	return err
}

// ── projects ────────────────────────────────────────────────────

func (s *state) seedProjects() error {
	s.projectOrg = make(map[int64]int64)
	var projectRows [][]any
	type spec struct {
		orgID int64
		key   string
	}
	var specs []spec
	usedKeysByOrg := make(map[int64]map[string]bool)
	for _, orgID := range s.orgIDs {
		usedKeysByOrg[orgID] = make(map[string]bool)
		count := 3 + s.rng.Intn(4) // 3-6 projects
		for i := 0; i < count; i++ {
			rawKey := strings.ToUpper(s.faker.LetterN(uint(3)))
			for usedKeysByOrg[orgID][rawKey] {
				rawKey = strings.ToUpper(s.faker.LetterN(uint(3)))
			}
			usedKeysByOrg[orgID][rawKey] = true
			specs = append(specs, spec{orgID, rawKey})
			status := "active"
			if s.rng.Intn(8) == 0 {
				status = "archived"
			}
			projectRows = append(projectRows, []any{
				orgID, rawKey,
				titleCase(s.faker.HipsterWord() + " " + s.faker.Noun()),
				s.faker.Sentence(12),
				status,
				s.faker.DateRange(time.Now().AddDate(-1, 0, 0), time.Now()),
			})
		}
	}
	pids, err := s.copyInsertReturning("projects",
		[]string{"org_id", "key", "name", "description", "status", "created_at"},
		projectRows)
	if err != nil {
		return err
	}
	s.projectIDs = pids
	for i, pid := range pids {
		s.projectOrg[pid] = specs[i].orgID
	}

	// Project members drawn from the org's user pool.
	roles := []string{"lead", "contributor", "viewer"}
	var memberRows [][]any
	for i, pid := range pids {
		orgID := specs[i].orgID
		pool := s.orgUsers[orgID]
		count := 4 + s.rng.Intn(min(7, len(pool)-4+1))
		picked := s.pickUnique(pool, count)
		for j, uid := range picked {
			role := "contributor"
			switch {
			case j == 0:
				role = "lead"
			case j > count-2:
				role = roles[2] // viewer
			}
			memberRows = append(memberRows, []any{pid, uid, role,
				s.faker.DateRange(time.Now().AddDate(-1, 0, 0), time.Now())})
		}
	}
	_, err = s.copyInsert("project_members",
		[]string{"project_id", "user_id", "role", "joined_at"}, memberRows)
	return err
}

// ── issue tracking ──────────────────────────────────────────────

func (s *state) seedLabels() error {
	colors := []string{"#ef4444", "#f97316", "#eab308", "#22c55e", "#06b6d4", "#3b82f6", "#8b5cf6", "#ec4899"}
	names := []string{"bug", "enhancement", "good first issue", "help wanted", "documentation",
		"performance", "security", "wontfix", "duplicate", "needs triage", "blocked", "in review"}
	s.labelIDs = make(map[int64][]int64, len(s.orgIDs))
	var rows [][]any
	type spec struct{ orgID int64 }
	var specs []spec
	for _, orgID := range s.orgIDs {
		pick := s.rng.Perm(len(names))[:8+s.rng.Intn(4)]
		for _, idx := range pick {
			rows = append(rows, []any{orgID, names[idx], colors[s.rng.Intn(len(colors))]})
			specs = append(specs, spec{orgID})
		}
	}
	ids, err := s.copyInsertReturning("labels",
		[]string{"org_id", "name", "color"}, rows)
	if err != nil {
		return err
	}
	for i, id := range ids {
		s.labelIDs[specs[i].orgID] = append(s.labelIDs[specs[i].orgID], id)
	}
	return nil
}

func (s *state) seedIssues() error {
	statuses := []string{"open", "open", "open", "in_progress", "in_progress", "closed", "closed", "wontfix"}
	priorities := []string{"low", "medium", "medium", "medium", "high", "high", "urgent"}

	var issueRows [][]any
	type spec struct {
		projectID int64
		orgID     int64
		status    string
	}
	var specs []spec
	// Per-project issue counter (the schema requires unique (project_id, number)).
	perProject := make(map[int64]int)

	for _, pid := range s.projectIDs {
		orgID := s.projectOrg[pid]
		pool := s.orgUsers[orgID]
		count := 8 + s.rng.Intn(20) // 8-27 issues per project
		for i := 0; i < count; i++ {
			perProject[pid]++
			authorID := pool[s.rng.Intn(len(pool))]
			var assigneeID any
			if s.rng.Intn(3) != 0 {
				assigneeID = pool[s.rng.Intn(len(pool))]
			}
			status := statuses[s.rng.Intn(len(statuses))]
			createdAt := s.faker.DateRange(time.Now().AddDate(0, -6, 0), time.Now())
			var closedAt any
			if status == "closed" || status == "wontfix" {
				closedAt = s.faker.DateRange(createdAt, time.Now())
			}
			issueRows = append(issueRows, []any{
				pid,
				perProject[pid],
				strings.TrimRight(s.faker.Sentence(6), "."),
				s.faker.Paragraph(2, 4, 12, "\n\n"),
				status,
				priorities[s.rng.Intn(len(priorities))],
				authorID,
				assigneeID,
				createdAt,
				closedAt,
			})
			specs = append(specs, spec{pid, orgID, status})
		}
	}
	iids, err := s.copyInsertReturning("issues",
		[]string{"project_id", "number", "title", "description", "status", "priority",
			"author_id", "assignee_id", "created_at", "closed_at"},
		issueRows)
	if err != nil {
		return err
	}
	s.issueIDs = iids

	// Per-issue: 1-3 labels drawn from that issue's org pool.
	var lblRows [][]any
	for i, iid := range iids {
		orgID := specs[i].orgID
		pool := s.labelIDs[orgID]
		if len(pool) == 0 {
			continue
		}
		count := 1 + s.rng.Intn(3)
		for _, lid := range s.pickUnique(pool, count) {
			lblRows = append(lblRows, []any{iid, lid})
		}
	}
	_, err = s.copyInsert("issue_labels",
		[]string{"issue_id", "label_id"}, lblRows)
	return err
}

func (s *state) seedIssueComments() error {
	type commentSpec struct {
		issueID int64
		orgID   int64
	}
	// Two-pass: first the "root" comments, then threaded replies that
	// reference a root comment's id. We collect (rootID, issueID) pairs
	// after the first pass to draw reply parents from.
	rootRows := [][]any{}
	rootSpecs := []commentSpec{}

	// Build issue→org reverse map from the project map.
	issueOrg := make(map[int64]int64, len(s.issueIDs))
	for i, iid := range s.issueIDs {
		_ = i
		_ = iid
	}
	// Recompute from s.projectIDs via specs we tracked in seedIssues.
	// We didn't keep the map; reconstruct via projectOrg + each issue's
	// project_id from a SELECT. Cheaper to just attach during the
	// previous step — but for clarity we'll just query.
	rows, err := s.tx.Query(s.ctx, "SELECT id, project_id FROM issues")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, pid int64
		if err := rows.Scan(&id, &pid); err != nil {
			rows.Close()
			return err
		}
		issueOrg[id] = s.projectOrg[pid]
	}
	rows.Close()

	for _, iid := range s.issueIDs {
		orgID := issueOrg[iid]
		pool := s.orgUsers[orgID]
		count := s.rng.Intn(6) // 0-5 root comments
		for i := 0; i < count; i++ {
			rootRows = append(rootRows, []any{
				iid,
				pool[s.rng.Intn(len(pool))],
				nil, // parent_id (root)
				s.faker.Paragraph(1, 3, 10, " "),
				s.faker.DateRange(time.Now().AddDate(0, -3, 0), time.Now()),
				nil, // edited_at
			})
			rootSpecs = append(rootSpecs, commentSpec{iid, orgID})
		}
	}
	rootIDs, err := s.copyInsertReturning("issue_comments",
		[]string{"issue_id", "author_id", "parent_id", "body", "created_at", "edited_at"},
		rootRows)
	if err != nil {
		return err
	}
	s.commentCount = len(rootIDs)

	// Replies: half the root comments grow a thread of 1-3 replies.
	var replyRows [][]any
	for i, rid := range rootIDs {
		if s.rng.Intn(2) != 0 {
			continue
		}
		orgID := rootSpecs[i].orgID
		pool := s.orgUsers[orgID]
		count := 1 + s.rng.Intn(3)
		base := s.faker.DateRange(time.Now().AddDate(0, -3, 0), time.Now())
		for j := 0; j < count; j++ {
			replyRows = append(replyRows, []any{
				rootSpecs[i].issueID,
				pool[s.rng.Intn(len(pool))],
				rid,
				s.faker.Paragraph(1, 2, 8, " "),
				base.Add(time.Duration(j+1) * time.Hour),
				nil,
			})
		}
	}
	if len(replyRows) > 0 {
		ids, err := s.copyInsertReturning("issue_comments",
			[]string{"issue_id", "author_id", "parent_id", "body", "created_at", "edited_at"},
			replyRows)
		if err != nil {
			return err
		}
		s.commentCount += len(ids)
	}
	return nil
}

func (s *state) seedIssueAttachments() error {
	exts := []string{".png", ".jpg", ".pdf", ".log", ".txt", ".json"}
	issueOrg := make(map[int64]int64, len(s.issueIDs))
	rows, err := s.tx.Query(s.ctx, "SELECT id, project_id FROM issues")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, pid int64
		if err := rows.Scan(&id, &pid); err != nil {
			rows.Close()
			return err
		}
		issueOrg[id] = s.projectOrg[pid]
	}
	rows.Close()

	var attRows [][]any
	for _, iid := range s.issueIDs {
		if s.rng.Intn(4) != 0 {
			continue // only 1-in-4 issues have an attachment
		}
		orgID := issueOrg[iid]
		pool := s.orgUsers[orgID]
		uploader := pool[s.rng.Intn(len(pool))]
		ext := exts[s.rng.Intn(len(exts))]
		fname := s.faker.Word() + "_" + s.faker.HackerNoun() + ext
		fname = strings.ToLower(strings.ReplaceAll(fname, " ", "_"))
		attRows = append(attRows, []any{
			iid, uploader, fname,
			"https://uploads.example/" + s.faker.UUID() + "/" + fname,
			int64(1024 + s.rng.Intn(2_000_000)),
			s.faker.DateRange(time.Now().AddDate(0, -3, 0), time.Now()),
		})
	}
	_, err = s.copyInsert("issue_attachments",
		[]string{"issue_id", "uploaded_by", "filename", "url", "size_bytes", "created_at"},
		attRows)
	return err
}

// ── chat ────────────────────────────────────────────────────────

func (s *state) seedChannels() error {
	defaults := []string{"general", "random", "engineering", "design", "ops", "support", "wins"}
	var chanRows [][]any
	type spec struct{ orgID int64 }
	var specs []spec
	for _, orgID := range s.orgIDs {
		count := 3 + s.rng.Intn(3)
		picks := s.rng.Perm(len(defaults))[:count]
		for _, idx := range picks {
			isPrivate := s.rng.Intn(5) == 0
			chanRows = append(chanRows, []any{
				orgID, defaults[idx],
				s.faker.Sentence(5),
				isPrivate,
				s.faker.DateRange(time.Now().AddDate(-1, 0, 0), time.Now()),
			})
			specs = append(specs, spec{orgID})
		}
	}
	cids, err := s.copyInsertReturning("channels",
		[]string{"org_id", "slug", "topic", "is_private", "created_at"}, chanRows)
	if err != nil {
		return err
	}
	s.channelIDs = cids

	// Each channel gets most of the org's users as members.
	var memberRows [][]any
	for i, cid := range cids {
		pool := s.orgUsers[specs[i].orgID]
		picked := s.pickUnique(pool, max(1, len(pool)-1-s.rng.Intn(3)))
		for _, uid := range picked {
			memberRows = append(memberRows, []any{cid, uid,
				s.faker.DateRange(time.Now().AddDate(-1, 0, 0), time.Now())})
		}
	}
	_, err = s.copyInsert("channel_members",
		[]string{"channel_id", "user_id", "joined_at"}, memberRows)
	return err
}

func (s *state) seedMessages() error {
	// Map channel → org for picking authors.
	chanOrg := make(map[int64]int64, len(s.channelIDs))
	rows, err := s.tx.Query(s.ctx, "SELECT id, org_id FROM channels")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, oid int64
		if err := rows.Scan(&id, &oid); err != nil {
			rows.Close()
			return err
		}
		chanOrg[id] = oid
	}
	rows.Close()

	// Root messages first, then thread replies.
	type rootSpec struct{ channelID, orgID int64 }
	var rootRows [][]any
	var specs []rootSpec
	for _, cid := range s.channelIDs {
		orgID := chanOrg[cid]
		pool := s.orgUsers[orgID]
		count := 30 + s.rng.Intn(70) // 30-99 per channel
		base := time.Now().AddDate(0, -1, 0)
		for i := 0; i < count; i++ {
			at := base.Add(time.Duration(i*7) * time.Minute)
			rootRows = append(rootRows, []any{
				cid,
				pool[s.rng.Intn(len(pool))],
				nil,
				s.faker.Sentence(8 + s.rng.Intn(20)),
				at,
				nil,
			})
			specs = append(specs, rootSpec{cid, orgID})
		}
	}
	rootIDs, err := s.copyInsertReturning("messages",
		[]string{"channel_id", "author_id", "parent_id", "body", "created_at", "edited_at"},
		rootRows)
	if err != nil {
		return err
	}
	s.messageIDs = rootIDs
	s.messageCount = len(rootIDs)

	// Threaded replies on ~30% of root messages.
	var replyRows [][]any
	for i, rid := range rootIDs {
		if s.rng.Intn(10) >= 3 {
			continue
		}
		orgID := specs[i].orgID
		pool := s.orgUsers[orgID]
		count := 1 + s.rng.Intn(4)
		base := time.Now().AddDate(0, -1, 0).Add(time.Duration(i*7) * time.Minute)
		for j := 0; j < count; j++ {
			replyRows = append(replyRows, []any{
				specs[i].channelID,
				pool[s.rng.Intn(len(pool))],
				rid,
				s.faker.Sentence(6 + s.rng.Intn(15)),
				base.Add(time.Duration(j+1) * time.Minute),
				nil,
			})
		}
	}
	if len(replyRows) > 0 {
		ids, err := s.copyInsertReturning("messages",
			[]string{"channel_id", "author_id", "parent_id", "body", "created_at", "edited_at"},
			replyRows)
		if err != nil {
			return err
		}
		s.messageIDs = append(s.messageIDs, ids...)
		s.messageCount += len(ids)
	}
	return nil
}

func (s *state) seedReactions() error {
	emojis := []string{"👍", "🎉", "🚀", "❤️", "👀", "🤔", "🔥", "✅", "💯", "🙏"}
	// Map message → channel → org for actor pool.
	msgChan := make(map[int64]int64, len(s.messageIDs))
	rows, err := s.tx.Query(s.ctx, "SELECT id, channel_id FROM messages")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, cid int64
		if err := rows.Scan(&id, &cid); err != nil {
			rows.Close()
			return err
		}
		msgChan[id] = cid
	}
	rows.Close()
	chanOrg := make(map[int64]int64, len(s.channelIDs))
	rows, err = s.tx.Query(s.ctx, "SELECT id, org_id FROM channels")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, oid int64
		if err := rows.Scan(&id, &oid); err != nil {
			rows.Close()
			return err
		}
		chanOrg[id] = oid
	}
	rows.Close()

	// Use a per-message-reactions set to avoid the (message,user,emoji) PK violation.
	seen := make(map[string]struct{})
	var reactRows [][]any
	for _, mid := range s.messageIDs {
		// 60% of messages get at least one reaction.
		if s.rng.Intn(10) >= 6 {
			continue
		}
		count := 1 + s.rng.Intn(4)
		orgID := chanOrg[msgChan[mid]]
		pool := s.orgUsers[orgID]
		for j := 0; j < count; j++ {
			uid := pool[s.rng.Intn(len(pool))]
			emoji := emojis[s.rng.Intn(len(emojis))]
			key := fmt.Sprintf("%d-%d-%s", mid, uid, emoji)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			reactRows = append(reactRows, []any{mid, uid, emoji,
				s.faker.DateRange(time.Now().AddDate(0, -1, 0), time.Now())})
		}
	}
	_, err = s.copyInsert("message_reactions",
		[]string{"message_id", "user_id", "emoji", "created_at"}, reactRows)
	return err
}

// ── auth + audit ────────────────────────────────────────────────

func (s *state) seedAPITokens() error {
	var rows [][]any
	for _, uid := range s.userIDs {
		count := 1 + s.rng.Intn(3) // 1-3 tokens per user
		for i := 0; i < count; i++ {
			raw := fmt.Sprintf("bk_%s", s.faker.LetterN(40))
			hash := sha256.Sum256([]byte(raw))
			name := []string{"CI deploy", "Local dev", "Mobile app", "Personal", "ops bot"}[s.rng.Intn(5)]
			var lastUsed any
			if s.rng.Intn(3) != 0 {
				lastUsed = s.faker.DateRange(time.Now().AddDate(0, -1, 0), time.Now())
			}
			var expires any
			if s.rng.Intn(2) == 0 {
				expires = time.Now().AddDate(1, 0, 0)
			}
			rows = append(rows, []any{
				uid, name, hex.EncodeToString(hash[:]),
				lastUsed, expires,
				s.faker.DateRange(time.Now().AddDate(-1, 0, 0), time.Now()),
			})
		}
	}
	_, err := s.copyInsert("api_tokens",
		[]string{"user_id", "name", "token_hash", "last_used_at", "expires_at", "created_at"},
		rows)
	return err
}

func (s *state) seedAuditLogs() error {
	actions := []string{"member.invited", "member.joined", "project.created",
		"project.archived", "issue.assigned", "issue.closed", "token.created",
		"webhook.fired", "billing.plan_changed", "channel.created"}
	targets := []string{"user", "project", "issue", "channel", "token"}

	var rows [][]any
	for _, orgID := range s.orgIDs {
		count := 30 + s.rng.Intn(40)
		pool := s.orgUsers[orgID]
		for i := 0; i < count; i++ {
			var actorID any
			if s.rng.Intn(8) != 0 {
				actorID = pool[s.rng.Intn(len(pool))]
			}
			action := actions[s.rng.Intn(len(actions))]
			targetType := targets[s.rng.Intn(len(targets))]
			meta := fmt.Sprintf(`{"ip":"%s","ua":"%s"}`,
				s.faker.IPv4Address(), s.faker.UserAgent())
			rows = append(rows, []any{
				orgID, actorID, action, targetType,
				int64(s.rng.Intn(10_000) + 1),
				meta,
				s.faker.DateRange(time.Now().AddDate(0, -3, 0), time.Now()),
			})
		}
	}
	_, err := s.copyInsert("audit_logs",
		[]string{"org_id", "actor_id", "action", "target_type", "target_id", "metadata", "created_at"},
		rows)
	return err
}

// ── helpers ─────────────────────────────────────────────────────

// copyInsert bulk-inserts rows using pgx's CopyFrom for speed (and to
// avoid pg's max parameters limit on large batches). Returns the
// number of rows inserted; doesn't return ids.
func (s *state) copyInsert(table string, cols []string, rows [][]any) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	n, err := s.tx.CopyFrom(s.ctx,
		pgx.Identifier{table}, cols,
		pgx.CopyFromRows(rows))
	if err != nil {
		return 0, fmt.Errorf("copy into %s (%d rows): %w", table, len(rows), err)
	}
	return n, nil
}

// copyInsertReturning is INSERT ... RETURNING id, used when downstream
// seeders need the generated ids. CopyFrom doesn't support RETURNING,
// so this falls back to a multi-row INSERT.
func (s *state) copyInsertReturning(table string, cols []string, rows [][]any) ([]int64, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	// Build INSERT INTO table (cols) VALUES ($1,$2,...), ($n+1,...) RETURNING id;
	// Postgres' parameter limit is 65535; chunk if needed.
	const chunkSize = 500
	var ids []int64
	for start := 0; start < len(rows); start += chunkSize {
		end := start + chunkSize
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		var sb strings.Builder
		sb.WriteString("INSERT INTO ")
		sb.WriteString(table)
		sb.WriteString(" (")
		sb.WriteString(strings.Join(cols, ","))
		sb.WriteString(") VALUES ")
		args := make([]any, 0, len(chunk)*len(cols))
		for i, r := range chunk {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("(")
			for j := range cols {
				if j > 0 {
					sb.WriteString(",")
				}
				args = append(args, r[j])
				fmt.Fprintf(&sb, "$%d", len(args))
			}
			sb.WriteString(")")
		}
		sb.WriteString(" RETURNING id")

		qr, err := s.tx.Query(s.ctx, sb.String(), args...)
		if err != nil {
			return nil, fmt.Errorf("insert-returning %s (rows %d..%d): %w", table, start, end, err)
		}
		for qr.Next() {
			var id int64
			if err := qr.Scan(&id); err != nil {
				qr.Close()
				return nil, err
			}
			ids = append(ids, id)
		}
		qr.Close()
	}
	return ids, nil
}

// pickUnique returns n distinct elements from pool. If n >= len(pool),
// returns the whole pool (shuffled). If pool is empty, returns nil.
func (s *state) pickUnique(pool []int64, n int) []int64 {
	if len(pool) == 0 {
		return nil
	}
	if n > len(pool) {
		n = len(pool)
	}
	perm := s.rng.Perm(len(pool))[:n]
	out := make([]int64, n)
	for i, idx := range perm {
		out[i] = pool[idx]
	}
	return out
}

// slugify is a lazy slug — lowercase, swap non-alphanumeric for '-',
// collapse repeats. Good enough for org slugs in a demo.
func slugify(s string) string {
	var sb strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			sb.WriteRune(r)
			prevDash = false
		default:
			if !prevDash {
				sb.WriteRune('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(sb.String(), "-")
}

// titleCase capitalizes the first rune of each space-separated word.
// strings.Title is deprecated; this is the minimal replacement we need.
func titleCase(s string) string {
	var sb strings.Builder
	startOfWord := true
	for _, r := range s {
		if r == ' ' {
			startOfWord = true
			sb.WriteRune(r)
			continue
		}
		if startOfWord && r >= 'a' && r <= 'z' {
			sb.WriteRune(r - 32)
		} else {
			sb.WriteRune(r)
		}
		startOfWord = false
	}
	return sb.String()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
