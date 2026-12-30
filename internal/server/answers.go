package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/dispatch/internal/annals"
	"github.com/orchard-suite/dispatch/internal/answers"
	"github.com/orchard-suite/dispatch/internal/incident"
	"github.com/orchard-suite/dispatch/internal/notice"
	"github.com/orchard-suite/dispatch/internal/store"
)

// UseAnswers carries what people say back to the product that asked.
func (s *Server) UseAnswers(c *answers.Carrier) { s.answers = c }

// apiAddresses takes the whole set of addresses a product takes mail at.
// The product is the token's name, as for an event. A personal token and
// the shared secret name no product, so neither may.
func (s *Server) apiAddresses(w http.ResponseWriter, r *http.Request, by caller) {
	ctx, producer := r.Context(), string(by)
	refuse := func(status int, why string) {
		s.logRequest(ctx, slog.LevelWarn, "addresses refused", r, "producer", producer, "reason", why)
		writeError(w, status, why)
	}
	if !issued(r) {
		refuse(http.StatusForbidden, "addresses are registered with a product's own token, from Settings")
		return
	}
	var body struct {
		Addresses *[]string `json:"addresses"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil || body.Addresses == nil {
		refuse(http.StatusBadRequest, `the body must be {"addresses": [...]} as JSON`)
		return
	}
	list, err := notice.NormalAddresses(*body.Addresses)
	if err != nil {
		refuse(http.StatusBadRequest, err.Error())
		return
	}
	if len(list) > 0 {
		if s.answers == nil || !s.answers.ReadsMail() {
			refuse(http.StatusConflict, "this desk reads no mail")
			return
		}
		if !s.answers.Takes(producer) {
			refuse(http.StatusConflict, "this desk knows no door that takes "+producer+"'s answers; ANSWERS_TO names it")
			return
		}
		for _, a := range list {
			// The desk's own address may be a person's too; a product is
			// given one of its own, never everything that comes.
			if strings.EqualFold(a, s.answers.From) {
				refuse(http.StatusBadRequest, "that is the address dispatch itself sends from; use one of the product's own, such as one with +"+producer+" before the @")
				return
			}
		}
	}
	now := time.Now()
	err = s.store.RegisterAddresses(ctx, producer, list, now)
	if errors.Is(err, store.ErrAddressTaken) {
		refuse(http.StatusConflict, err.Error())
		return
	}
	if s.failed(w, r, err, "addresses") {
		return
	}
	s.logRequest(ctx, slog.LevelInfo, "addresses registered", r, "producer", producer, "addresses", len(list))
	s.desk.Annals().Decide(ctx, annals.Decision{Verb: "addresses.register", Kind: "producer", ID: producer, By: incident.System(producer),
		Key: fmt.Sprintf("producer:%s:addresses.register:%d", producer, now.UnixNano()), Labels: map[string]string{"addresses": strconv.Itoa(len(list))}, At: now})
	writeJSON(w, http.StatusOK, map[string]int{"addresses": len(list)})
}

// apiAnswerFile gives a product one file of an answer it was handed. Only
// the product the answer went to has it.
func (s *Server) apiAnswerFile(w http.ResponseWriter, r *http.Request, by caller) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || !issued(r) {
		s.logRequest(r.Context(), slog.LevelWarn, "answer file refused", r, "producer", string(by))
		writeError(w, http.StatusNotFound, "no such file")
		return
	}
	f, err := s.store.AnswerFile(r.Context(), string(by), r.PathValue("id"), n)
	if errors.Is(err, store.ErrNotFound) {
		s.logRequest(r.Context(), slog.LevelWarn, "answer file refused: not this product's", r, "producer", string(by))
		writeError(w, http.StatusNotFound, "no such file")
		return
	}
	if s.failed(w, r, err, "file") {
		return
	}
	// What a stranger sent is never shown as a page from this address.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	w.Header().Set("Content-Length", strconv.Itoa(len(f.Data)))
	_, _ = w.Write(f.Data)
}
