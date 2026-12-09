package native

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TBU-305: explicit supersede on store. A caller that knows a new memory
// replaces older ones names them; each gets a `contradicts` edge from the
// new memory. Search already ranks the older end of a contradicts edge last
// and marks it superseded_by (TBU-207), so nothing on the read side changes.
//
// The edge matches what the Python store_memory(supersedes=...) writes, so
// the two writers produce the same rows:
const (
	supersedeRelationship = "contradicts"
	supersedeCreatedBy    = "caller"
	supersedeReason       = "explicit_supersede"
	supersedeAuditOp      = "supersede_declared"
)

// SupersedeFailure reports an edge that could not be written after the
// memory was stored. Same shape as the Python response's supersede_failed.
type SupersedeFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// normalizeSupersedes parses each id as a UUID, lower-cases it and drops
// duplicates, keeping the caller's order. The error names every malformed
// id, so one call reports them all.
func normalizeSupersedes(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out, bad []string
	seen := map[string]struct{}{}
	for _, raw := range ids {
		u, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			bad = append(bad, raw)
			continue
		}
		id := u.String()
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("supersedes: not a memory id: %s", strings.Join(bad, ", "))
	}
	return out, nil
}

// checkSupersedesExist fails unless every id is a memory in profile. It runs
// before the embedding call and the insert, so a bad id leaves nothing
// half-applied: a stored memory whose supersede link is missing would let the
// old memory keep ranking as current.
func checkSupersedesExist(ctx context.Context, cfg *Config, backend, profile string, ids []string) error {
	var found []string
	var err error
	switch backend {
	case "postgres":
		found, err = existingIDsPostgres(ctx, cfg, profile, ids)
	case "supabase":
		found, err = existingIDsSupabase(ctx, cfg, profile, ids)
	default:
		return fmt.Errorf("supersedes: unknown backend %q", backend)
	}
	if err != nil {
		return fmt.Errorf("supersedes: look up ids: %w", err)
	}
	have := make(map[string]struct{}, len(found))
	for _, id := range found {
		have[strings.ToLower(id)] = struct{}{}
	}
	var missing []string
	for _, id := range ids {
		if _, ok := have[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("supersedes: no memory in profile %q with id: %s", profile, strings.Join(missing, ", "))
	}
	return nil
}

func existingIDsPostgres(ctx context.Context, cfg *Config, profile string, ids []string) ([]string, error) {
	conn, err := pgx.Connect(ctx, cfg.Database.URL)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx,
		`SELECT id::text FROM memories WHERE id = ANY($1::uuid[]) AND profile = $2`, ids, profile)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func existingIDsSupabase(ctx context.Context, cfg *Config, profile string, ids []string) ([]string, error) {
	client, err := newSupabaseClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("supabase client: %w", err)
	}
	q := url.Values{
		"select":  {"id"},
		"profile": {"eq." + profile},
		"id":      {"in.(" + strings.Join(ids, ",") + ")"},
	}
	raw, err := client.selectTable(ctx, q)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out, nil
}

// writeSupersedeEdges writes one caller edge per target and an audit event
// for the ones that landed. The memory is already stored, so failures are
// returned for the result rather than raised: an error here would make the
// caller retry and store the memory twice.
func writeSupersedeEdges(ctx context.Context, cfg *Config, backend, newID, profile, source string, targets []string) ([]string, []SupersedeFailure) {
	written := make([]string, 0, len(targets))
	var failed []SupersedeFailure
	fail := func(id string, err error) {
		slog.Warn("native store: supersede edge failed; memory was written", "id", newID, "target", id, "err", err)
		failed = append(failed, SupersedeFailure{ID: id, Error: err.Error()})
	}
	edgeMeta := map[string]any{"reason": supersedeReason}
	auditMeta := func() map[string]any {
		return map[string]any{"superseded_ids": written, "client": "ogham-cli"}
	}
	var sourceArg any
	if source != "" {
		sourceArg = source
	}

	switch backend {
	case "postgres":
		conn, err := pgx.Connect(ctx, cfg.Database.URL)
		if err != nil {
			for _, id := range targets {
				fail(id, fmt.Errorf("connect: %w", err))
			}
			return written, failed
		}
		defer func() { _ = conn.Close(ctx) }()
		meta, _ := json.Marshal(edgeMeta)
		for _, id := range targets {
			_, err := conn.Exec(ctx, `
INSERT INTO memory_relationships (source_id, target_id, relationship, strength, created_by, metadata)
VALUES ($1::uuid, $2::uuid, $3::relationship_type, 1.0, $4, $5::jsonb)`,
				newID, id, supersedeRelationship, supersedeCreatedBy, meta)
			if err != nil {
				fail(id, err)
				continue
			}
			written = append(written, id)
		}
		if len(written) > 0 {
			am, _ := json.Marshal(auditMeta())
			if _, err := conn.Exec(ctx, `
INSERT INTO audit_log (profile, operation, resource_id, outcome, source, result_ids, result_count, metadata)
VALUES ($1, $2, $3::uuid, 'success', $4, $5::uuid[], $6, $7::jsonb)`,
				profile, supersedeAuditOp, newID, sourceArg, written, len(written), am); err != nil {
				slog.Warn("native store: supersede audit event failed", "id", newID, "err", err)
			}
		}
	case "supabase":
		client, err := newSupabaseClient(cfg)
		if err != nil {
			for _, id := range targets {
				fail(id, fmt.Errorf("supabase client: %w", err))
			}
			return written, failed
		}
		for _, id := range targets {
			row := map[string]any{
				"source_id":    newID,
				"target_id":    id,
				"relationship": supersedeRelationship,
				"strength":     1.0,
				"created_by":   supersedeCreatedBy,
				"metadata":     edgeMeta,
			}
			if _, err := client.postJSON(ctx, "/memory_relationships", row, nil); err != nil {
				fail(id, err)
				continue
			}
			written = append(written, id)
		}
		if len(written) > 0 {
			row := map[string]any{
				"profile":      profile,
				"operation":    supersedeAuditOp,
				"resource_id":  newID,
				"outcome":      "success",
				"result_ids":   written,
				"result_count": len(written),
				"metadata":     auditMeta(),
			}
			if source != "" {
				row["source"] = source
			}
			if _, err := client.postJSON(ctx, "/audit_log", row, nil); err != nil {
				slog.Warn("native store: supersede audit event failed", "id", newID, "err", err)
			}
		}
	default:
		for _, id := range targets {
			fail(id, fmt.Errorf("unknown backend %q", backend))
		}
	}
	return written, failed
}
