package universe

import (
	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
)

// logAuditSink routes cmdsys audit records through the process logger under
// CatCmdsysAudit.
//
// It replaces the NoopAuditSink the dispatcher shipped with, which meant a
// mesh-delivered command left no trace anywhere: InvokeLocal emitted nothing,
// and ext/admin's audit ring is fed only by its HTTP handlers. "Caller.ID is
// preserved for audit" was satisfied by a field nobody read.
//
// Records are logged rather than pushed into the admin ring because
// InvokeAsPeer runs on hosts and gateways, while the ring lives on the
// coordinator — surfacing them there needs a transport of its own.
//
// The category is in StartupCategories, so the trail is on by default; an
// operator silences it with `log off cmdsys:audit`. Each line carries the
// command's arguments as the dispatcher recorded them: cmdsys.AuditArgs has
// already replaced every cmd:"secret" value with cmdsys.RedactedMarker, so
// this sink never holds a plaintext secret.
type logAuditSink struct {
	log *logger.Logger
}

func (s logAuditSink) Emit(r cmdsys.AuditRecord) {
	if s.log == nil {
		return
	}
	// Only the terminal record is worth a line; the "start" phase doubles
	// every entry and carries nothing the "done" phase lacks.
	if r.Phase != "done" {
		return
	}
	via := "local"
	if r.PeerID != "" {
		via = "peer=" + r.PeerID
	}
	args := ""
	if len(r.ArgsJSON) > 0 {
		args = " args=" + string(r.ArgsJSON)
	}
	if r.OK {
		s.log.Log(CatCmdsysAudit, "cmdsys: %s caller=%q src=%d %s%s ok in %dms",
			r.Verb, r.CallerID, r.Source, via, args, r.DurationMS)
		return
	}
	s.log.Log(CatCmdsysAudit, "cmdsys: %s caller=%q src=%d %s%s FAILED %s: %s",
		r.Verb, r.CallerID, r.Source, via, args, r.Error, r.Detail)
}
