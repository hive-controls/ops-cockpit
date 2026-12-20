package app

import (
	"github.com/hive-controls/ops-cockpit/internal/approvals"
	"github.com/hive-controls/ops-cockpit/internal/bus"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/memory"
	"github.com/hive-controls/ops-cockpit/internal/nodes"
	"github.com/hive-controls/ops-cockpit/internal/retention"
	"github.com/hive-controls/ops-cockpit/internal/rooms"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/stream"
)

// features is the one list of features, in the fixed order their
// migrations are applied and their routes registered. Lanes do not edit it.
// The approvals lane is in the list whatever cfg says, so its tables exist on
// every database; cfg.Approvals decides only whether it serves routes and
// advertises its capability.
func features(cfg config.Config, st *stream.Stream, sess *session.Service) []feature.Feature {
	return []feature.Feature{
		sess.Feature(),
		bus.Feature(),
		memory.Feature(),
		nodes.Feature(),
		rooms.Feature(),
		approvals.Feature(cfg.Approvals),
		st.Feature(),
		retention.Feature(),
	}
}
