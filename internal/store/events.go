package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"example.org/auguard/internal/events"
	"github.com/mattn/go-sqlite3"
)

var ErrDuplicateEvent = errors.New("duplicate event")

func recordAudit(ctx context.Context, tx *sql.Tx, request, actor, action, target, outcome, hash, now string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO audit(request_id,actor_id,action,target_id,outcome,details_hash,created_at) VALUES(?,?,?,?,?,?,?)",
		request, actor, action, target, outcome, hash, now)
	return err
}

func (s *Store) RecordEvent(ctx context.Context, requestID, actorID string, ev events.Event, decision events.Decision) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	if decision != events.Rule(ev) {
		return errors.New("decision does not match event and policy")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := stamp(s.now())
	if _, err := tx.ExecContext(ctx, "INSERT INTO events(id,kind,severity,message,artifact,created_at) VALUES(?,?,?,?,?,?)",
		ev.ID, ev.Kind, ev.Severity, ev.Message, ev.Artifact, now); err != nil {
		if sqliteConstraint(err, sqlite3.ErrConstraintPrimaryKey) {
			return ErrDuplicateEvent
		}
		return fmt.Errorf("insert event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO decisions(event_id,action,reason,created_at) VALUES(?,?,?,?)",
		decision.EventID, decision.Action, decision.Reason, now); err != nil {
		return fmt.Errorf("insert decision: %w", err)
	}
	if err := recordAudit(ctx, tx, requestID, actorID, "ingest", ev.ID, "allowed", "", now); err != nil {
		return fmt.Errorf("insert audit: %w", err)
	}
	return tx.Commit()
}

func (s *Store) ListDecisions(ctx context.Context) ([]events.Decision, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT e.id,e.kind,e.severity,e.message,COALESCE(e.artifact,''),d.action,d.reason FROM decisions d JOIN events e ON e.id=d.event_id ORDER BY e.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var decisions []events.Decision
	for rows.Next() {
		var ev events.Event
		var d events.Decision
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.Severity, &ev.Message, &ev.Artifact, &d.Action, &d.Reason); err != nil {
			return nil, err
		}
		d.EventID = ev.ID
		if err := ev.Validate(); err != nil || d != events.Rule(ev) {
			return nil, errors.New("invalid stored decision")
		}
		decisions = append(decisions, d)
	}
	return decisions, rows.Err()
}
