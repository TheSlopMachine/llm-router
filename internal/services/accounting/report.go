package accounting

import (
	"context"
	"sync"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// Server names what answered a request: a provider of this router, or a
// network peer under the same provider id.
type Server struct {
	ProviderID string
	Model      models.ModelId
	// Peer marks an answer a network peer served on its own keys.
	Peer bool
}

// Report collects what serving one client request used. The edge attaches it
// to the request context, the router fills it, and Record reads it. The
// methods accept a nil Report: probes and other internal calls have none.
type Report struct {
	mutex sync.Mutex
	// server is empty for a request that only reads a stored object.
	server Server
	// used is what a plugin of this router reported, and usedBy the provider
	// and model it served as.
	used   luaplugin.RequestRecord
	usedBy Server
	video  *VideoCompletion
}

// VideoCompletion is a video job that finished in this request. The request
// that submitted the job had no cost yet.
type VideoCompletion struct {
	Server
	// Seconds is the requested length of the video.
	Seconds int
	// CostUSD is the cost the upstream reported, or nil.
	CostUSD *float64
}

type reportKey struct{}

// WithReport attaches a fresh report to a request context.
func WithReport(ctx context.Context) context.Context {
	return context.WithValue(ctx, reportKey{}, &Report{})
}

// ReportFrom returns the report of a request context, or nil.
func ReportFrom(ctx context.Context) *Report {
	report, _ := ctx.Value(reportKey{}).(*Report)
	return report
}

// ServedBy notes what answered the request. For a virtual model that is the
// member that answered.
func (report *Report) ServedBy(server Server) {
	if report == nil {
		return
	}
	report.mutex.Lock()
	defer report.mutex.Unlock()
	report.server = server
}

// Use notes what a plugin of this router reported for a request.
func (report *Report) Use(providerID string, model models.ModelId, used luaplugin.RequestRecord) {
	if report == nil {
		return
	}
	report.mutex.Lock()
	defer report.mutex.Unlock()
	report.used, report.usedBy = used, Server{ProviderID: providerID, Model: model}
}

// CompleteVideo notes that a video job finished.
func (report *Report) CompleteVideo(video VideoCompletion) {
	if report == nil {
		return
	}
	report.mutex.Lock()
	defer report.mutex.Unlock()
	report.video = &video
}

// read returns what answered the request and the finished video job, if any.
func (report *Report) read() (Server, *VideoCompletion) {
	if report == nil {
		return Server{}, nil
	}
	report.mutex.Lock()
	defer report.mutex.Unlock()
	return report.server, report.video
}

// usedAs returns what the plugin behind a server reported. It is empty for
// peers and built-in backends.
func (report *Report) usedAs(server Server) luaplugin.RequestRecord {
	if report == nil {
		return luaplugin.RequestRecord{}
	}
	report.mutex.Lock()
	defer report.mutex.Unlock()
	if report.usedBy != server {
		return luaplugin.RequestRecord{}
	}
	return report.used
}

// lastUsed returns the last local plugin attempt recorded on this request,
// even when the request failed before ServedBy ran.
func (report *Report) lastUsed() (Server, luaplugin.RequestRecord) {
	if report == nil {
		return Server{}, luaplugin.RequestRecord{}
	}
	report.mutex.Lock()
	defer report.mutex.Unlock()
	return report.usedBy, report.used
}
