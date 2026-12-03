package server

import (
	"time"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/notify"
	"github.com/alekzonder/onedeploy/internal/planner"
	"github.com/alekzonder/onedeploy/internal/reconciler"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// noteQueueSize is how many notifications may wait for onenotify; more
// are dropped with a warning.
const noteQueueSize = 256

// noteDrain is how long Close lets the queued notifications go out.
const noteDrain = 5 * time.Second

// stepLogLines is how many lines of the log of a failed step an
// apply-failed notification carries.
const stepLogLines = 20

// notifier takes the notifications of the server; *notify.Queue is one.
// Post must not block.
type notifier interface {
	Wants(kind string) bool
	Post(m notify.Message)
}

// setUpNotify makes the queue of notifications when notify is enabled.
func (s *Server) setUpNotify() {
	n := s.cfg.Notify
	if !n.Enabled {
		return
	}
	on := map[string]bool{}
	for _, k := range n.On {
		on[k] = true
	}
	s.noteQueue = notify.NewQueue(&notify.Sender{Command: n.Command, Config: n.Config, Channels: n.Channels, Tags: n.Tags,
		On: on, Log: s.log}, noteQueueSize)
	s.notes = s.noteQueue
}

// post hands the message build makes to the notifier, when notify is on
// and wants the kind; build reads the store only then.
func (s *Server) post(kind string, build func() notify.Message) {
	if s.notes == nil || !s.notes.Wants(kind) {
		return
	}
	s.notes.Post(build())
}

// notifyEvent logs an event of automation and notifies it with what the
// store knows about it.
func (s *Server) notifyEvent(e reconciler.Event) {
	var plan, deployment int64
	if e.Plan != nil {
		plan = e.Plan.ID
	}
	if e.Deployment != nil {
		deployment = e.Deployment.ID
	}
	s.log.Info("event", "kind", e.Kind, "product", e.Product, "environment", e.Environment, "plan", plan,
		"deployment", deployment, "text", e.Text)
	s.post(e.Kind, func() notify.Message {
		d := s.eventDetails(&e)
		return notify.Text(e, d)
	})
}

// eventDetails reads what the text of an event needs: the deploy mode,
// the release of the plan's source, the deployment with its steps as
// stored, and the last lines of the log of a failed step. What cannot be
// read is left out of the text.
func (s *Server) eventDetails(e *reconciler.Event) notify.Details {
	d := notify.Details{Approve: s.cfg.Products[e.Product].Environments[e.Environment].Deploy == config.DeployApprove}
	if e.Plan != nil {
		if n, ok := planner.ReleaseOf(e.Plan.Source); ok {
			if row, err := s.st.Release(e.Product, n); err == nil {
				d.Release = &notify.Release{Number: n, Commit: row.Revision, Subject: row.Subject}
			}
		}
	}
	if e.Deployment == nil {
		return d
	}
	if full, err := s.st.Deployment(e.Deployment.ID); err == nil {
		e.Deployment = full
	} else {
		s.log.Warn("notification: read the deployment", "deployment", e.Deployment.ID, "error", err)
	}
	for _, st := range e.Deployment.Steps {
		if st.Status != "failed" {
			continue
		}
		rows, err := s.st.LogTail(e.Deployment.ID, st.Agent, st.Service, stepLogLines)
		if err != nil {
			s.log.Warn("notification: read the log of the failed step", "deployment", e.Deployment.ID, "error", err)
		}
		for _, r := range rows {
			d.StepLog = append(d.StepLog, r.Text)
		}
		break
	}
	return d
}

// releaseRejected acts on a rejected release newly stored, pushed or taken
// from the registry: it is logged at warn and notified.
func (s *Server) releaseRejected(product string, row store.ReleaseRow) {
	s.log.Warn("release rejected", "product", product, "number", row.Number, "reason", row.Reason)
	s.post(notify.KindReleaseRejected, func() notify.Message {
		return notify.ReleaseRejected(product, row.Number, row.Reason, commitOf(row.Doc))
	})
}

// commitOf reads the commit and its subject from a release document that
// was rejected, as far as it can be read; nil when it names none.
func commitOf(doc []byte) *notify.Release {
	var head struct {
		Revision string `yaml:"revision"`
		Subject  string `yaml:"subject"`
	}
	if err := yaml.Unmarshal(doc, &head); err != nil || head.Revision == "" && head.Subject == "" {
		return nil
	}
	return &notify.Release{Commit: head.Revision, Subject: head.Subject}
}
