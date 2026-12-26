package httpapi

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

func (s *Server) handleInfoRefs(w http.ResponseWriter, r *http.Request) {
	// Git never sends HX-Request; a boosted link here would have htmx swap
	// the ref advertisement, ref names and all, into the page.
	if uiserver.DeflectHTMX(w, r) {
		return
	}
	repoRec := ctxRepo(r)
	service := r.URL.Query().Get("service")
	if service != "git-upload-pack" && service != "git-receive-pack" {
		http.Error(w, "unknown service", 400)
		return
	}
	// info/refs is a single GET endpoint that advertises capabilities for
	// either upload-pack (clone/fetch) or receive-pack (push). The route is
	// gated by requirePerm(PermRead) so public repos let anonymous fetch
	// through; push needs an explicit check here so the git CLI is
	// refused at the negotiation step (refusePush: a Basic challenge, or a
	// reader's message) instead of being told the push is allowed and
	// then failing later. It is the receive-pack route's PermLanePush: a
	// writer, or a signed-in user who may push into their own lane, whose
	// refs pre-receive then checks.
	if service == "git-receive-pack" && !s.admitScopedPush(w, r, repoRec) {
		return
	}
	if service == "git-receive-pack" && !authz.Allows(authz.PermLanePush, ctxUser(r), repoRec) && !integrationPushes(r, repoRec) {
		s.refusePush(w, r, repoRec)
		return
	}
	// An archived repo takes no push from anyone; refusing at the
	// advertise means git fails before it sends a pack. Clone and fetch
	// go on.
	if service == "git-receive-pack" && repoRec.Archived() {
		writeGitRepoArchived(w, repoRec)
		return
	}
	// A signed-in user without write can push only into their own lane
	// (pre-receive refuses them any other ref), and lane objects count
	// against the contributor, never the repo owner: the owner's plan,
	// sync and size gates below do not apply to them. The lane caps do.
	ownerGated := service == "git-receive-pack" && (authz.CanWrite(ctxUser(r), repoRec) || integrationPushes(r, repoRec))
	// Fast-fail read-only namespaces at the advertise step, before the git CLI
	// ever transfers a pack: a namespace over its plan limits refuses every
	// push regardless of what the pushed ref updates contain. Site admins
	// bypass every plan gate.
	if ownerGated && !s.isSiteAdmin(r) {
		if reason := s.repoReadOnlyReason(r.Context(), repoRec); reason != nil {
			s.captureReadOnlyRejection(r, repoRec.Namespace, reason)
			s.writePlanReadOnly(w, reason)
			return
		}
	}
	// Monthly sync-operation ceiling: same posture and same step as
	// the read-only check above -- refuse at the advertise, before any pack
	// transfer. Never gates upload-pack, so an over-quota namespace can still
	// be cloned and fetched.
	if ownerGated && !s.isSiteAdmin(r) && s.syncQuotaExceeded(r.Context(), repoRec.Namespace) {
		s.captureSyncQuotaRejection(r, repoRec.Namespace)
		s.writeSyncQuotaExceeded(w, repoRec.Namespace)
		return
	}
	// Low-disk read-only mode: refuse pushes at the advertise step,
	// before any pack transfer, while the data volume is below its free-space
	// low-water mark. Upload-pack (clone/fetch) is never gated, and there is
	// no admin bypass: the limit is physical, not policy.
	if service == "git-receive-pack" && !s.storageWritable() {
		writeStorageReadOnly(w)
		return
	}
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		http.Error(w, err.Error(), 404)
		return
	}
	if err := s.transport.RepoExists(r.Context(), repoRec.RepoID()); err != nil {
		writeRepoExistsErr(w, r, err)
		return
	}
	// No size-cap fast-fail at the advertise step: a repo at its cap must
	// still advertise so a deletion-only push (branch pruning) can negotiate.
	// The RPC handler refuses anything beyond that tiny allowance.

	release, ok := s.acquireGitSlot(w, r, repoRec, service)
	if !ok {
		return
	}
	defer release()

	w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
	w.Header().Set("Cache-Control", cachePrivate)
	w.Header().Set("Pragma", "no-cache")

	ww := &wroteWriter{ResponseWriter: w}
	if err := s.transport.AdvertiseRefs(r.Context(), gitTransportRequest(r, repoRec, service), ww); err != nil {
		log.ErrorContext(r.Context(), "info/refs", "err", err, "service", service)
		writeGitFailure(ww, r, err)
	}
}

// requirePush gates the receive-pack RPC as requirePerm(PermLanePush)
// would, answering a refused caller as handleInfoRefs does (refusePush).
func (s *Server) requirePush(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repoRec := ctxRepo(r)
		if !s.admitScopedPush(w, r, repoRec) {
			return
		}
		if authz.Allows(authz.PermLanePush, ctxUser(r), repoRec) || integrationPushes(r, repoRec) {
			next.ServeHTTP(w, r)
			return
		}
		s.refusePush(w, r, repoRec)
	})
}

// scopedTokenID is the id of the scoped token r authenticated with, "" for
// any other credential: what a server-built push carries so the git side
// holds it to the token's branches.
func scopedTokenID(r *http.Request) string {
	if sp, ok := scopedOf(r); ok {
		return sp.Token.ID
	}
	return ""
}

// admitScopedPush reports whether a push made with a scoped token may go
// on to receive-pack: the token has push and its user can write rec.
// Pre-receive then judges each ref (gitcallbacks.scopedPushAccess). A
// refusal is a 403 with a plain-text body git prints as remote: lines,
// never a 401: git would read a 401 as bad credentials, and its helpers
// would erase the token. True, writing nothing, for any other credential.
func (s *Server) admitScopedPush(w http.ResponseWriter, r *http.Request, rec *registry.Repo) bool {
	sp, ok := scopedOf(r)
	if !ok {
		return true
	}
	name := rec.QualifiedName()
	switch {
	case !sp.Token.Has(scopedtokens.ScopePush):
		http.Error(w, "gs-token-scope: this token may only read "+name+"; it cannot push.", http.StatusForbidden)
		return false
	case !authz.CanWrite(ctxUser(r), rec):
		http.Error(w, "error: the token's user has no write access to "+name+".\n"+
			"Ask an owner of "+name+" for write access.", http.StatusForbidden)
		return false
	}
	return true
}

// refusePush answers a push its caller may not make. A signed-in reader
// (of a private repo, where there are no lanes) gets a 403 whose
// plain-text body git prints as remote: lines: a 401 would tell git the
// credentials are wrong, so it would report a failed sign-in and have
// its credential helpers erase a good token. Anyone else gets deny's
// 401 and Basic challenge, so git asks its helpers for credentials.
func (s *Server) refusePush(w http.ResponseWriter, r *http.Request, rec *registry.Repo) {
	u := ctxUser(r)
	switch {
	case u == nil:
		s.deny(w, r)
		return
	case !authz.CanRead(u, rec):
		writeErr(w, http.StatusForbidden, "forbidden", "")
		return
	}
	name := rec.QualifiedName()
	http.Error(w, "error: you have read access to "+name+", but pushing to it needs write access.\n"+
		"Ask an owner of "+name+" for write access.", http.StatusForbidden)
}

func (s *Server) handleRPC(service string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repoRec := ctxRepo(r)
		// Archived: refused here too, for a client that skips a fresh
		// advertise; pre-receive refuses it again (AuthorizePush).
		if service == "git-receive-pack" && repoRec.Archived() {
			writeGitRepoArchived(w, repoRec)
			return
		}
		// A lane contributor (no write) is not held to the owner's plan,
		// sync and size gates; see handleInfoRefs.
		ownerGated := service == "git-receive-pack" && (authz.CanWrite(ctxUser(r), repoRec) || integrationPushes(r, repoRec))
		// Defense in depth: handleInfoRefs already gates the advertise step,
		// but some clients skip a fresh advertise before issuing the RPC (e.g.
		// a reused connection), so re-check here. Never gates git-upload-pack:
		// fetch/clone must keep working for a read-only namespace.
		if ownerGated && !s.isSiteAdmin(r) {
			if reason := s.repoReadOnlyReason(r.Context(), repoRec); reason != nil {
				s.captureReadOnlyRejection(r, repoRec.Namespace, reason)
				s.writePlanReadOnly(w, reason)
				return
			}
		}
		// Monthly sync-operation ceiling, re-checked here for the same
		// reason: a client reusing a connection can reach the RPC without a
		// fresh advertise. Never gates upload-pack.
		if ownerGated && !s.isSiteAdmin(r) && s.syncQuotaExceeded(r.Context(), repoRec.Namespace) {
			s.captureSyncQuotaRejection(r, repoRec.Namespace)
			s.writeSyncQuotaExceeded(w, repoRec.Namespace)
			return
		}
		// Low-disk read-only mode, re-checked here for clients that
		// skip a fresh advertise. Never gates upload-pack.
		if service == "git-receive-pack" && !s.storageWritable() {
			writeStorageReadOnly(w)
			return
		}
		if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
			http.Error(w, err.Error(), 404)
			return
		}
		// A push skips the check: the app's repo lookup (ctxRepo) already
		// answers 404 for a repo that is not there, and the push's lease
		// refuses a deleted one, so the check would only cost a round trip
		// to Postgres.
		if service != "git-receive-pack" {
			if err := s.transport.RepoExists(r.Context(), repoRec.RepoID()); err != nil {
				writeRepoExistsErr(w, r, err)
				return
			}
		}
		// git's HTTP client gzips any request body over 1 KiB and marks it
		// Content-Encoding: gzip; a hand-rolled transport has to decode that
		// itself before the bytes reach the subprocess. Decoding
		// happens BEFORE the size caps below so that they measure the pack
		// git will actually receive, never the compressed length.
		if !decodeRequestBody(w, r) {
			return
		}
		// Size caps: refuse up front when the declared body size
		// exceeds the effective per-push cap, and pass the cap to
		// receive-pack itself (below) so the pack stream of a chunked upload
		// with no Content-Length is still cut off at the limit. A repo
		// already at or over its per-repo cap is not refused outright:
		// deletion-only pushes must keep working so a capped repo's branches
		// can still be pruned. Admission there is by CONTENT, not size: the
		// body (bounded to deleteOnlyPushAllowance whether or not a
		// Content-Length was declared) is buffered and its pkt-line command
		// section parsed, and only pure ref deletions proceed. Size alone
		// would let an at-cap repo grow forever via sub-allowance content
		// pushes, and receive.maxInputSize would not stop a chunked request
		// from streaming unbounded ref-update commands: it bounds only the
		// pack stream, never the command section, which is why the over-cap
		// branch reads through http.MaxBytesReader instead of trusting git.
		var packCap int64
		if service == "git-receive-pack" {
			var over *overRepoCap
			if ownerGated {
				packCap, over = s.receivePackCap(r.Context(), repoRec.Namespace, repoRec.Name, s.isSiteAdmin(r))
			} else {
				// The repo's size caps are the owner's; a lane push gets
				// the operator's pack cap and the lane push cap below.
				packCap = s.cfg.Limits.MaxPackBytes
			}
			if !integrationPushes(r, repoRec) {
				packCap = lanePushCap(packCap, s.cfg.Limits.LaneMaxPushBytes, ctxUser(r), repoRec)
			}
			switch {
			case over != nil && r.ContentLength > deleteOnlyPushAllowance:
				s.writeRepoOverSizeCap(w, over)
				return
			case over != nil:
				// Deletion-sized, or chunked with the length unknown: buffer
				// up to the allowance and admit only a pure-deletion command
				// section. A body that overruns the allowance mid-read or
				// carries any create/update command is a content push and is
				// refused with the friendly 413.
				body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, deleteOnlyPushAllowance))
				if err != nil || !deleteOnlyCommands(body) {
					s.writeRepoOverSizeCap(w, over)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				// Belt and braces for the subprocess: the allowance,
				// tightened by any smaller per-push cap, still bounds
				// receive-pack's own input, so a repo over its cap never
				// admits more than one under its cap would.
				packCap = deleteOnlyPushAllowance
				if mp := s.cfg.Limits.MaxPackBytes; mp > 0 && mp < packCap {
					packCap = mp
				}
			case packCap > 0 && r.ContentLength > packCap:
				writePushOverSizeCap(w, r.ContentLength, packCap)
				return
			case packCap > 0:
				// Normal path, capped: the declared-length check above never
				// sees a chunked body, and receive.maxInputSize bounds only
				// the pack stream, so bound the WHOLE body generously here.
				// The preamble slack on top of the cap covers the non-pack
				// sections (commands, shallow lines, push options): room for
				// thousands of ref updates, nowhere near unbounded.
				r.Body = http.MaxBytesReader(w, r.Body, packCap+maxPushPreambleBytes)
			}
		}

		release, ok := s.acquireGitSlot(w, r, repoRec, service)
		if !ok {
			return
		}
		defer release()

		w.Header().Set("Content-Type", "application/x-"+service+"-result")
		w.Header().Set("Cache-Control", cachePrivate)

		req := gitTransportRequest(r, repoRec, service)
		ww := &wroteWriter{ResponseWriter: w}
		var err error
		if service == "git-receive-pack" {
			// packCap becomes receive.maxInputSize: git itself aborts the
			// transfer at the cap and cleans up its quarantine. It stays 0
			// (no cap) for upload-pack.
			_, err = s.transport.ReceivePack(r.Context(),
				gitserver.ReceivePackRequest{TransportRequest: req, MaxPackBytes: packCap}, r.Body, ww)
		} else {
			err = s.transport.UploadPack(r.Context(), req, r.Body, ww)
		}
		if err != nil {
			log.ErrorContext(r.Context(), "rpc", "err", err, "service", service)
			writeGitFailure(ww, r, err)
		}
		if service == "git-receive-pack" {
			// The push may have grown (or, for deletions, changed) the repo;
			// drop the cached size so the next admission re-measures.
			s.storageCounter().Invalidate(repoRec.Namespace, repoRec.Name)
		}
	}
}

// decodeRequestBody replaces r.Body with the decoded stream when the request
// declares a Content-Encoding, and answers the request itself when it cannot.
// It returns false when a response was written.
//
// git's remote-curl gzips any smart-HTTP request body larger than 1024 bytes
// (use_gzip && 1024 < rpc->len). That includes every full clone of a repo
// with about twenty or more refs (the want list alone crosses the line), a
// protocol v2 ls-refs with a few ref-prefixes, and a push updating fifteen
// or more refs. Before this decode the gzip bytes were piped into
// upload-pack as if they were pkt-lines; it died with exit 128 and the client
// saw an empty 200 ("expected 'packfile'", "the remote end hung up
// unexpectedly"). git-http-backend decodes the body itself; so do we.
//
// Only gzip is decoded, because it is the only encoding git sends. Any other
// value is refused with 415 rather than piped through, since undecoded bytes
// would produce exactly the silent failure this exists to end. The declared
// Content-Length is the compressed size and says nothing about the pack, so
// it is cleared for the caps that follow: they bound the decoded stream.
func decodeRequestBody(w http.ResponseWriter, r *http.Request) bool {
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
		return true
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, "gitstack: request body is not valid gzip: "+err.Error(), http.StatusBadRequest)
			return false
		}
		r.Body = gzipBody{Reader: zr, raw: r.Body}
		r.ContentLength = -1
		r.Header.Del("Content-Encoding")
		r.Header.Del("Content-Length")
		return true
	default:
		http.Error(w, "gitstack: unsupported Content-Encoding "+strconv.Quote(enc)+"; git sends gzip or none",
			http.StatusUnsupportedMediaType)
		return false
	}
}

// gzipBody is the decoded request body: reads come from the gzip reader,
// Close releases both it and the underlying connection body.
type gzipBody struct {
	*gzip.Reader
	raw io.ReadCloser
}

func (b gzipBody) Close() error {
	zerr := b.Reader.Close()
	rerr := b.raw.Close()
	if zerr != nil {
		return zerr
	}
	return rerr
}

// acquireGitSlot runs the request through the git subprocess governor and
// registers the subprocess with the drain tracker. On success the caller
// must invoke the returned release func once the subprocess exits. On
// overload, or while the server is draining for shutdown, it writes the 503
// response itself and returns ok=false: a plain-text body (the git CLI
// surfaces it verbatim) plus Retry-After so well-behaved clients back off.
// The drain refusal is checked first and needs no governor slot: info/refs
// goes through here too, so a client that starts a push during the drain is
// told at the advertise step and never uploads a pack the server cannot
// finish receiving.
func (s *Server) acquireGitSlot(w http.ResponseWriter, r *http.Request, repoRec *registry.Repo, service string) (func(), bool) {
	if s.draining.Load() {
		w.Header().Set("Retry-After", "10")
		http.Error(w, "gitstack: the server is restarting; retry shortly",
			http.StatusServiceUnavailable)
		return nil, false
	}
	ctx, endSpan := s.tel.Span(r.Context(), "git.governor.acquire")
	release, err := s.gitGov.acquire(ctx,
		repoRec.Namespace+"/"+repoRec.Name, gitPrincipal(r))
	endSpan()
	if err != nil {
		w.Header().Set("Retry-After", "10")
		http.Error(w, "gitstack: too many concurrent git operations; retry shortly",
			http.StatusServiceUnavailable)
		return nil, false
	}
	done := s.gitInflight.add(gitProc{
		Service:   service,
		Repo:      repoRec.Namespace + "/" + repoRec.Name,
		Principal: gitPrincipal(r),
		Started:   time.Now(),
	})
	return func() { done(); release() }, true
}

// gitPrincipal keys per-principal git concurrency: the user ULID when the
// request authenticated, else the client IP (anonymous fetches of public
// repos land here).
func gitPrincipal(r *http.Request) string {
	if ulid, ok := AuthorULID(r.Context()); ok {
		return userPrincipal(ulid)
	}
	if p, ok := r.Context().Value(ctxKeyIntegration).(integrationPrincipal); ok {
		return "integration:" + p.IntegrationID
	}
	return "ip:" + clientip.RateKey(r)
}

// userPrincipal is gitPrincipal's key for an authenticated user.
func userPrincipal(ulid string) string { return "user:" + ulid }

// gitTransportRequest describes one smart-HTTP exchange for the git side:
// the negotiated wire protocol (Git-Protocol header) and the authenticated
// user, whom the pre-receive hook attributes the push and its resolves to,
// and whether they pushed with an agent's token.
func gitTransportRequest(r *http.Request, repoRec *registry.Repo, service string) gitserver.TransportRequest {
	req := gitserver.TransportRequest{
		Repo:     repoRec.RepoID(),
		Service:  service,
		Protocol: r.Header.Get("Git-Protocol"),
	}
	if ulid, ok := AuthorULID(r.Context()); ok {
		req.ActorULID = ulid
		req.ActorAgent = AgentToken(r.Context())
		if sp, ok := scopedOf(r); ok {
			// A scoped token: pre-receive holds the push to its branches.
			req.ActorToken = sp.Token.ID
		}
	} else if p, ok := principalOf(r, repoRec); ok {
		// An integration's token: the push gate reads its scopes.
		req.ActorULID = p.Actor()
	}
	return req
}

// writeRepoExistsErr answers a request whose repo the transport could not
// find: 404 when the repo is not there, and 503 when the git side could
// not tell (under the storage core, Postgres not answering), so a client
// retries instead of reading the repo as gone.
func writeRepoExistsErr(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, gitserver.ErrRepoNotFound) {
		http.NotFound(w, r)
		return
	}
	log.WarnContext(r.Context(), "git: repo existence check", "err", err)
	w.Header().Set("Retry-After", "10")
	http.Error(w, "gitstack: the repository's storage is not answering; retry shortly", http.StatusServiceUnavailable)
}

// wroteWriter is the response of a git request, noting whether anything
// was written: a failure before the first byte can still be answered
// with a status of its own.
type wroteWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *wroteWriter) Write(p []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(p)
}

func (w *wroteWriter) WriteHeader(code int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *wroteWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *wroteWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// writeGitFailure answers a git request whose transport failed before it
// wrote anything, instead of leaving the client an empty 200 it reads as
// a hung-up remote: 404 for a repo gone since the request was admitted,
// and 503 with Retry-After for the rest (the repo's write held past the
// push's wait, the storage not answering), which git prints and gs
// retries. Once the transport has written, git's own protocol carried
// whatever it could, and nothing is added.
func writeGitFailure(w *wroteWriter, r *http.Request, err error) {
	if w.wrote {
		return
	}
	if errors.Is(err, gitserver.ErrRepoNotFound) {
		http.NotFound(w, r)
		return
	}
	msg := "gitstack: the repository could not be served right now; retry shortly"
	if errors.Is(err, gitserver.ErrRepoBusy) {
		msg = "gitstack: another push to this repository is still running; retry shortly"
	}
	w.Header().Set("Retry-After", "10")
	http.Error(w, msg, http.StatusServiceUnavailable)
}
