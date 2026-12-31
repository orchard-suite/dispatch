package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/orchard-suite/dispatch/internal/incident"
)

// SetRole gives a person a role on an incident, or takes it away with "".
func (s *Store) SetRole(ctx context.Context, q querier, id int64, role, person string) error {
	if person == "" {
		_, err := q.ExecContext(ctx, `DELETE FROM incident_roles WHERE incident_id = ? AND role = ?`, id, role)
		return err
	}
	_, err := q.ExecContext(ctx, `INSERT INTO incident_roles (incident_id, role, person) VALUES (?, ?, ?) ON CONFLICT (incident_id, role) DO UPDATE SET person = excluded.person`, id, role, person)
	return err
}

// Roles is who holds each role on an incident.
func (s *Store) Roles(ctx context.Context, id int64) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT role, person FROM incident_roles WHERE incident_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var role, person string
		if err := rows.Scan(&role, &person); err != nil {
			return nil, err
		}
		out[role] = person
	}
	return out, rows.Err()
}

// AddLink ties one incident to another.
func (s *Store) AddLink(ctx context.Context, q querier, from, to int64, kind, by string, at time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO incident_links (from_id, to_id, kind, by_whom, at) VALUES (?, ?, ?, ?, ?) ON CONFLICT (from_id, to_id) DO UPDATE SET kind = excluded.kind`, from, to, kind, by, fmtTime(at))
	return err
}

// Links lists the incidents tied to one, either way.
func (s *Store) Links(ctx context.Context, id int64) ([]incident.Link, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT l.to_id, i.title, l.kind, l.by_whom, l.at, 1 FROM incident_links l JOIN incidents i ON i.id = l.to_id WHERE l.from_id = ?
UNION ALL SELECT l.from_id, i.title, l.kind, l.by_whom, l.at, 0 FROM incident_links l JOIN incidents i ON i.id = l.from_id WHERE l.to_id = ? ORDER BY 5`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []incident.Link
	for rows.Next() {
		var l incident.Link
		var at string
		var outgoing bool
		if err := rows.Scan(&l.ID, &l.Title, &l.Kind, &l.By, &at, &outgoing); err != nil {
			return nil, err
		}
		l.At, l.Into = parseTime(at), outgoing && l.Kind == "merged"
		out = append(out, l)
	}
	return out, rows.Err()
}

// MoveAlerts moves an incident's alerts to another, keeping the other's
// copy of any alert both hold.
func (s *Store) MoveAlerts(ctx context.Context, q querier, from, to int64) error {
	if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO alerts (incident_id, fingerprint, alertname, status, labels, annotations, starts_at, ends_at)
SELECT ?, fingerprint, alertname, status, labels, annotations, starts_at, ends_at FROM alerts WHERE incident_id = ?`, to, from); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `DELETE FROM alerts WHERE incident_id = ?`, from)
	return err
}

// Subscribe adds an address to the status page's followers, unconfirmed,
// and answers its token and whether to mail it a link to confirm. An
// address is mailed at most once a day and the page mails at most
// FollowsAnHour in an hour, so nobody can use it to fill a mailbox. One
// never confirmed is forgotten after a week.
func (s *Store) Subscribe(ctx context.Context, email string, at time.Time) (token string, send bool, err error) {
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM status_subscribers WHERE confirmed = 0 AND asked_at < ?`, fmtTime(at.Add(-7*24*time.Hour))); err != nil {
			return err
		}
		var confirmed bool
		var asked string
		err := tx.QueryRowContext(ctx, `SELECT token, confirmed, asked_at FROM status_subscribers WHERE email = ?`, email).Scan(&token, &confirmed, &asked)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		known := err == nil
		if known && (confirmed || at.Sub(parseTime(asked)) < 24*time.Hour) {
			return nil
		}
		var hour, followers int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE asked_at > ?), count(*) FILTER (WHERE confirmed = 1) FROM status_subscribers`, fmtTime(at.Add(-time.Hour))).Scan(&hour, &followers); err != nil {
			return err
		}
		if hour >= FollowsAnHour || followers >= 5000 {
			return ErrTooManyFollows
		}
		send = true
		if known {
			_, err := tx.ExecContext(ctx, `UPDATE status_subscribers SET asked_at = ? WHERE email = ?`, fmtTime(at), email)
			return err
		}
		b := make([]byte, 20)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		token = hex.EncodeToString(b)
		_, err = tx.ExecContext(ctx, `INSERT INTO status_subscribers (email, token, created_at, asked_at) VALUES (?, ?, ?, ?)`, email, token, fmtTime(at), fmtTime(at))
		return err
	})
	if err != nil {
		return "", false, err
	}
	return token, send, nil
}

// FollowsAnHour is how many links to confirm the status page mails in an hour.
const FollowsAnHour = 60

// ErrTooManyFollows is the status page asked to mail more than it does.
var ErrTooManyFollows = errors.New("the status page mails no more links to confirm for now")

// Following says whether token is a follower's.
func (s *Store) Following(ctx context.Context, token string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM status_subscribers WHERE token = ?`, token).Scan(&n)
	return n > 0, err
}

// Confirm confirms the follower a token names and says their address.
func (s *Store) Confirm(ctx context.Context, token string) (string, error) {
	var email string
	err := s.db.QueryRowContext(ctx, `UPDATE status_subscribers SET confirmed = 1 WHERE token = ? RETURNING email`, token).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return email, err
}

// Unsubscribe removes the follower a token names.
func (s *Store) Unsubscribe(ctx context.Context, token string) error {
	return s.affected(s.db.ExecContext(ctx, `DELETE FROM status_subscribers WHERE token = ?`, token))
}

// Follower is a confirmed follower of the status page.
type Follower struct {
	Email string
	Token string
}

// Followers lists the confirmed followers.
func (s *Store) Followers(ctx context.Context) ([]Follower, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT email, token FROM status_subscribers WHERE confirmed = 1 ORDER BY email`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Follower
	for rows.Next() {
		var f Follower
		if err := rows.Scan(&f.Email, &f.Token); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SetWork keeps the Vantage item that tracks an action item; it no
// longer waits to open.
func (s *Store) SetWork(ctx context.Context, id int64, key, url string) error {
	return s.affected(s.db.ExecContext(ctx, `UPDATE action_items SET work_item = ?, work_url = ?, work_wanted = 0 WHERE id = ?`, key, url, id))
}

// WorkToOpen lists the action items not done that wait for their Vantage
// item to open.
func (s *Store) WorkToOpen(ctx context.Context) ([]incident.ActionItem, error) {
	return s.actionItems(ctx, `done = 0 AND work_wanted = 1 AND work_item = ''`)
}

// OpenWork lists the action items not done that a Vantage item tracks.
func (s *Store) OpenWork(ctx context.Context) ([]incident.ActionItem, error) {
	return s.actionItems(ctx, `done = 0 AND work_item <> ''`)
}

// SetTeamsChannel keeps an incident's Teams channel, "team-id/channel-id".
func (s *Store) SetTeamsChannel(ctx context.Context, id int64, channel string) error {
	return s.affected(s.db.ExecContext(ctx, `UPDATE incidents SET teams_channel = ? WHERE id = ?`, channel, id))
}

// TeamsChannel is an incident's Teams channel, or "".
func (s *Store) TeamsChannel(ctx context.Context, id int64) (string, error) {
	var ch string
	err := s.db.QueryRowContext(ctx, `SELECT teams_channel FROM incidents WHERE id = ?`, id).Scan(&ch)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return ch, err
}
