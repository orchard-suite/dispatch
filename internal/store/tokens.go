package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"
)

// Token is an API credential dispatch issued. Only its hash is kept.
type Token struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	CreatedBy  string     `json:"created_by"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	// Person, when set, is who the token acts as: a change it makes is that
	// person's, as on the desk.
	Person string `json:"person,omitempty"`
	// Purpose is the one door the token opens, and it opens no other.
	Purpose Purpose `json:"purpose,omitempty"`
}

// Purpose is what a token is for.
type Purpose string

const (
	// ForProduct is a product's or a person's token: every door but those
	// that need a token of their own.
	ForProduct Purpose = ""
	// ForRouting reads and writes the desk's routing.
	ForRouting Purpose = "routing"
	// ForTexts brings in the texts people send and their delivery reports.
	ForTexts Purpose = "texts"
)

// ValidPurpose says whether p is one the desk knows.
func ValidPurpose(p Purpose) bool { return p == ForProduct || p == ForRouting || p == ForTexts }

// PersonTokenLife is how long a token that acts as a person opens the desk
// after that person was last on it themselves.
const PersonTokenLife = 30 * 24 * time.Hour

// ErrLapsed is a token whose person has not been on the desk for
// PersonTokenLife, or no longer holds a desk role.
var ErrLapsed = errors.New("the token's person has not been on the desk lately")

func hashToken(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// MintToken makes a product's token and returns its secret once.
func (s *Store) MintToken(ctx context.Context, name, by string) (Token, string, error) {
	return s.mint(ctx, Token{Name: name, CreatedBy: by})
}

// MintTokenFor makes a token that opens one door and returns its secret once.
func (s *Store) MintTokenFor(ctx context.Context, name, by string, p Purpose) (Token, string, error) {
	return s.mint(ctx, Token{Name: name, CreatedBy: by, Purpose: p})
}

// SetPurpose changes what a product's token opens. A person's token has
// none to change.
func (s *Store) SetPurpose(ctx context.Context, id string, p Purpose) error {
	return s.affected(s.db.ExecContext(ctx, `UPDATE tokens SET purpose = ? WHERE id = ? AND person = ''`, p, id))
}

// MintPersonToken makes a token that acts as one person, for their own
// agents, and returns its secret once. Making one is being on the desk.
func (s *Store) MintPersonToken(ctx context.Context, name, person string) (Token, string, error) {
	if err := s.LearnPerson(ctx, person, time.Now()); err != nil {
		return Token{}, "", err
	}
	return s.mint(ctx, Token{Name: name, CreatedBy: person, Person: person})
}

func (s *Store) mint(ctx context.Context, t Token) (Token, string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return Token{}, "", err
	}
	secret := "dsp_" + base64.RawURLEncoding.EncodeToString(raw)
	idRaw := make([]byte, 6)
	if _, err := rand.Read(idRaw); err != nil {
		return Token{}, "", err
	}
	t.ID, t.CreatedAt = hex.EncodeToString(idRaw), time.Now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO tokens (id, name, hash, created_at, created_by, person, purpose) VALUES (?, ?, ?, ?, ?, ?, ?)`, t.ID, t.Name, hashToken(secret), fmtTime(t.CreatedAt), t.CreatedBy, t.Person, t.Purpose)
	return t, secret, err
}

// VerifyToken finds the token a secret belongs to and notes the use. A
// secret nobody was given is ErrNotFound. A token that acts as a person
// lives only while they do: ErrNotFound once they are off People, and
// ErrLapsed once they have not been on the desk for PersonTokenLife.
func (s *Store) VerifyToken(ctx context.Context, secret string) (Token, error) {
	h := hashToken(secret)
	var t Token
	var created string
	var last sql.NullString
	var stored string
	var seen sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT t.id, t.name, t.hash, t.created_at, t.created_by, t.last_used_at, t.person, t.purpose, p.seen_at
FROM tokens t LEFT JOIN people p ON p.email = t.person AND t.person <> '' WHERE t.hash = ?`, h).
		Scan(&t.ID, &t.Name, &stored, &created, &t.CreatedBy, &last, &t.Person, &t.Purpose, &seen)
	if errors.Is(err, sql.ErrNoRows) || err == nil && subtle.ConstantTimeCompare([]byte(stored), []byte(h)) != 1 {
		return Token{}, ErrNotFound
	}
	if err != nil {
		return Token{}, err
	}
	if t.Person != "" {
		if !seen.Valid {
			return Token{}, ErrNotFound
		}
		if seen.String == "" || time.Since(parseTime(seen.String)) > PersonTokenLife {
			return Token{}, ErrLapsed
		}
	}
	t.CreatedAt = parseTime(created)
	t.LastUsedAt = parseTimePtr(last)
	_, _ = s.db.ExecContext(ctx, `UPDATE tokens SET last_used_at = ? WHERE id = ?`, fmtTime(time.Now()), t.ID)
	return t, nil
}

func (s *Store) Tokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at, created_by, last_used_at, person, purpose FROM tokens ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var t Token
		var created string
		var last sql.NullString
		if err := rows.Scan(&t.ID, &t.Name, &created, &t.CreatedBy, &last, &t.Person, &t.Purpose); err != nil {
			return nil, err
		}
		t.CreatedAt = parseTime(created)
		t.LastUsedAt = parseTimePtr(last)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) RevokeToken(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM tokens WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CountTokens(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM tokens`).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}
