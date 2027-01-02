package assistant

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/convproject"
	entriesapi "github.com/nwverse/persona/server/internal/assistant/entries"
	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/proto"
)

// The memory ledger's API is internal/assistant/entries (#7891): its routes, its RPC answers, the hub's live read
// grant and the same-machine proof. This is the root's side: the Service field's type, the accessor, and the hub's two
// ledger calls, which stay BusHub's. The package is imported as entriesapi because a root test declares a function named
// entries (inbox_chain_last_test.go).

// entriesRef is the Service field that holds the ledger's API (Service.entriesDial). The field keeps the name it had
// when it held only the node dial, which the API took with it: a new name would be a field the root ratchet names as
// gained while the root is over its field limit.
type entriesRef = atomic.Pointer[entriesapi.Component]

// entries is the Service's ledger API: made at its first use (New's routes), a Service a test builds as a literal too.
// Each collaborator callback reads the Service when called, never at construction: tests set s.hub after New.
func (s *Service) entries() *entriesapi.Component {
	if c := s.entriesDial.Load(); c != nil {
		return c
	}
	c := entriesapi.New(
		s,
		entriesapi.WithOwnerMachine(func(ctx context.Context) string { return s.settings(ctx).MachineID }),
		entriesapi.WithHub(func() Hub { return s.hub }),
		entriesapi.WithExtensionAccess(s.withExtensionReader, func(ctx context.Context) func(proto.AssistantEntry) bool {
			grant := readerGrant(ctx)
			trackUses := map[string]infoUse{}
			return func(e proto.AssistantEntry) bool {
				u, ok := trackUses[e.OriginSpace]
				if !ok {
					u = s.trackUse(ctx, e.OriginSpace)
					trackUses[e.OriginSpace] = u
				}
				return extensionHidesEntryWith(grant, u, e)
			}
		}),
	)
	s.entriesDial.CompareAndSwap(nil, c)
	return s.entriesDial.Load()
}

type entriesEventPublisher interface{ EntriesEvent(string, any) error }

func (b *BusHub) EntriesEvent(event string, params any) error { return b.notifyHub(event, params) }

// The hub supplies the authenticated extension ID; this live registry lookup is
// deliberately separate from the token's initial scope snapshot.
type entriesAuthorizer interface{ EntriesReadAccess(string) (bool, bool) }

func (b *BusHub) EntriesReadAccess(id string) (bool, bool) {
	if a, ok := b.opts.Extensions.(entriesAuthorizer); ok {
		return a.EntriesReadAccess(id)
	}
	return false, false
}

// The card decisions and the entries tool are internal/assistant/entrysources (#7891), which lists the ledger through
// the API above. Their root side is here too, so the root gains no file: the accessor, the names the rest of the
// package calls, and the Host adapter.

// The tags a card decision carries for its to-do and its direction, which leader_memory.go reads back.
const (
	entryTagTodoPrefix      = entrysources.TodoTagPrefix
	entryTagDirectionPrefix = entrysources.DirectionTagPrefix
)

// entrySources is the ledger's sources on the Service, made at each call: the component holds no state.
func (s *Service) entrySources() *entrysources.Component {
	var loadTodos func(context.Context) error
	if s.todoDB() != nil {
		loadTodos = s.ensureTodosLoaded
	}
	return entrysources.New(&entrySourcesHost{s}, entrysources.WithCollaborators(
		func() *meetingbook.Port { p := s.guestBook(); return &p },
		s.entries,
		s.book,
		loadTodos,
		func(ctx context.Context) *supervisionstore.Directory { d := s.supervisors(ctx); return &d },
		s.directions,
		func() *convproject.Book { return &s.convProjects },
	))
}

// ledgerCardDecisions writes the owner's answers to card ix into the ledger (todo_decisions.go and tools.go call it).
func (s *Service) ledgerCardDecisions(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string) error {
	return s.entrySources().CardDecisions(ctx, ix, r, status)
}

// toolEntries is the entries tool, decisions_query and decision_record (tools.go's dispatch calls it).
func (s *Service) toolEntries(ctx context.Context, machine, session, name string, args json.RawMessage) (string, error) {
	return s.entrySources().Tool(ctx, machine, session, name, args)
}

// entrySourcesHost is the ledger sources' Host: the Service it forwards to, held in a field (platform_host.go says
// why). Each method reads the Service when it is called.
type entrySourcesHost struct{ s *Service }

func (h *entrySourcesHost) Store() platform.Store           { return h.s.store() }
func (h *entrySourcesHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h *entrySourcesHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.s.session(ctx, machine, id)
}
func (h *entrySourcesHost) OwnerMachine(ctx context.Context) string {
	return h.s.settings(ctx).MachineID
}
func (h *entrySourcesHost) RecallMemory(ctx context.Context, session string, entries []proto.AssistantEntry) []proto.AssistantEntry {
	return h.s.recallMemory(ctx, session, entries).Entries
}

// RecallExtensionMemory handles both active keyword queries and legacy tag/channel recalls, journaling delivered entries.
func (h *entrySourcesHost) RecallExtensionMemory(ctx context.Context, machine, session, project string, q entrysources.RecallQuery) ([]proto.AssistantEntry, string) {
	var recalled []proto.AssistantEntry
	var omitted string
	if q.Query() != "" {
		recalled, omitted = h.s.recallExtensionMemoryByQuery(ctx, machine, session, project, q)
	} else {
		slug, name := entrysources.ResolveRecallProject(ctx, machine, session, project, q, h.s.resolveRecallProject)
		for _, m := range h.s.recallExtensionMemoryFor(ctx, session, q, slug, name) {
			recalled = append(recalled, proto.AssistantEntry{ID: proto.AssistantEntryID(m.ID), Text: m.Text, MemoryExtension: m.Extension})
		}
	}
	if len(recalled) > 0 {
		delivered := make([]proto.AssistantEntry, 0, len(recalled))
		for _, m := range recalled {
			delivered = append(delivered, proto.AssistantEntry{ID: m.ID, Text: m.Text, MemoryExtension: m.MemoryExtension})
		}
		h.s.journalMemory(ctx, session, "", "recall", delivered, nil)
	}
	return recalled, omitted
}
