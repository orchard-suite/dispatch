package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/orchard-suite/dispatch/internal/notice"
)

// ErrAddressTaken is an address another producer already registered.
var ErrAddressTaken = errors.New("another producer registered this address")

// ReplyToken reads an event's sealed reply token.
func (s *Store) ReplyToken(ctx context.Context, eventID int64) (string, error) {
	var sealed string
	err := s.db.QueryRowContext(ctx, `SELECT token FROM event_replies WHERE event_id = ?`, eventID).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return sealed, err
}

// RegisterAddresses replaces the whole set of addresses one producer takes
// mail at. An address another producer holds is refused, named, with
// ErrAddressTaken, and nothing changes.
func (s *Store) RegisterAddresses(ctx context.Context, producer string, addresses []string, at time.Time) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM mail_addresses WHERE producer = ?`, producer); err != nil {
			return err
		}
		for _, a := range addresses {
			res, err := tx.ExecContext(ctx, `INSERT INTO mail_addresses (address, producer, registered_at) VALUES (?, ?, ?) ON CONFLICT (address) DO NOTHING`, a, producer, fmtTime(at))
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return fmt.Errorf("%w: %s", ErrAddressTaken, a)
			}
		}
		return nil
	})
}

// AddressProducer is who registered an address.
func (s *Store) AddressProducer(ctx context.Context, address string) (string, error) {
	var producer string
	err := s.db.QueryRowContext(ctx, `SELECT producer FROM mail_addresses WHERE address = ?`, address).Scan(&producer)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return producer, err
}

// AddAnswer stores an answer and its files, once: the same answer read
// again changes nothing and is false.
func (s *Store) AddAnswer(ctx context.Context, a notice.Answer) (fresh bool, err error) {
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO answers (id, kind, producer, medium, event_id, person, address, subject, sender, vouched, body, thread, received_at, state, next_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`,
			a.ID, string(a.Kind), a.Producer, string(a.Medium), a.EventID, a.Person, a.Address, a.Subject, a.Sender, a.Vouched, a.Text, threadJSON(a.Thread), fmtTime(a.At), string(notice.Pending), fmtTime(a.NextAt))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		fresh = true
		for i, f := range a.Files {
			if _, err := tx.ExecContext(ctx, `INSERT INTO answer_files (answer_id, n, name, type, size, sha256, quoted, data) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				a.ID, i, f.Name, f.Type, f.Size, f.SHA256, f.Quoted, f.Data); err != nil {
				return err
			}
		}
		return nil
	})
	return fresh && err == nil, err
}

func threadJSON(t *notice.Conversation) string {
	if t == nil {
		return ""
	}
	return jsonOf(t)
}

const answerColumns = `id, kind, producer, medium, event_id, person, address, subject, sender, vouched, body, thread, received_at, state, attempts, next_at, status, last_error, sent_at`

// Answer reads one answer, its files without their bytes.
func (s *Store) Answer(ctx context.Context, id string) (notice.Answer, error) {
	got, err := s.answers(ctx, `WHERE id = ?`, id)
	if err == nil && len(got) == 0 {
		return notice.Answer{}, ErrNotFound
	}
	if err != nil {
		return notice.Answer{}, err
	}
	return got[0], nil
}

// DueAnswers lists the answers whose time to be handed on has come, oldest
// first, their files without their bytes.
func (s *Store) DueAnswers(ctx context.Context, now time.Time, limit int) ([]notice.Answer, error) {
	return s.answers(ctx, `WHERE state = 'pending' AND next_at <= ? ORDER BY next_at, id LIMIT ?`, fmtTime(now), limit)
}

func (s *Store) answers(ctx context.Context, where string, args ...any) ([]notice.Answer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+answerColumns+` FROM answers `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []notice.Answer
	for rows.Next() {
		var a notice.Answer
		var kind, medium, thread, at, state, next string
		var sent sql.NullString
		if err := rows.Scan(&a.ID, &kind, &a.Producer, &medium, &a.EventID, &a.Person, &a.Address, &a.Subject, &a.Sender, &a.Vouched, &a.Text, &thread, &at, &state, &a.Attempts, &next, &a.Status, &a.LastError, &sent); err != nil {
			return nil, err
		}
		a.Kind, a.Medium, a.State = notice.AnswerKind(kind), notice.Medium(medium), notice.DeliveryState(state)
		a.At, a.NextAt, a.SentAt = parseTime(at), parseTime(next), parseTimePtr(sent)
		if thread != "" {
			if err := json.Unmarshal([]byte(thread), &a.Thread); err != nil {
				return nil, fmt.Errorf("answer %s: %w", a.ID, err)
			}
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range out {
		if out[i].Files, err = s.answerFiles(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) answerFiles(ctx context.Context, id string) ([]notice.File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, type, size, sha256, quoted FROM answer_files WHERE answer_id = ? ORDER BY n`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []notice.File
	for rows.Next() {
		var f notice.File
		if err := rows.Scan(&f.Name, &f.Type, &f.Size, &f.SHA256, &f.Quoted); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// AnswerFile reads one file of an answer to the producer, whole.
func (s *Store) AnswerFile(ctx context.Context, producer, id string, n int) (notice.File, error) {
	var f notice.File
	err := s.db.QueryRowContext(ctx, `SELECT f.name, f.type, f.size, f.sha256, f.data FROM answer_files f JOIN answers a ON a.id = f.answer_id WHERE a.producer = ? AND a.id = ? AND f.n = ?`, producer, id, n).
		Scan(&f.Name, &f.Type, &f.Size, &f.SHA256, &f.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// SaveAnswer writes what came of one attempt.
func (s *Store) SaveAnswer(ctx context.Context, a notice.Answer) error {
	_, err := s.db.ExecContext(ctx, `UPDATE answers SET state = ?, attempts = ?, next_at = ?, status = ?, last_error = ?, sent_at = ? WHERE id = ?`,
		string(a.State), a.Attempts, fmtTime(a.NextAt), a.Status, a.LastError, fmtTimePtr(a.SentAt), a.ID)
	return err
}

// ForgetAnswers deletes the answers that came before a time and wait for
// nothing, with their files.
func (s *Store) ForgetAnswers(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM answers WHERE state <> 'pending' AND received_at < ?`, fmtTime(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// InboxCursor is how far an inbox has been read; "" when never.
func (s *Store) InboxCursor(ctx context.Context, name string) (string, error) {
	var cursor string
	err := s.db.QueryRowContext(ctx, `SELECT cursor FROM inboxes WHERE name = ?`, name).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return cursor, err
}

// SaveInboxCursor keeps how far an inbox has been read.
func (s *Store) SaveInboxCursor(ctx context.Context, name, cursor string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO inboxes (name, cursor) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET cursor = excluded.cursor`, name, cursor)
	return err
}

// PersonByTeams reads the person whose Teams account is id.
func (s *Store) PersonByTeams(ctx context.Context, id string) (notice.Person, error) {
	p, err := scanPerson(s.db.QueryRowContext(ctx, `SELECT `+personColumns+` FROM people WHERE teams_id = ? AND teams_id <> ''`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}
