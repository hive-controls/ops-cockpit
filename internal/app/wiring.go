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
	"github.com/hive-controls/ops-cockpit/internal/webpush"
)

// features is the one list of features, in the fixed order their
// migrations are applied and their routes registered. Lanes do not edit it.
// The approvals lane is in the list whatever cfg says, so its tables exist on
// every database; cfg.Approvals decides only whether it serves routes and
// advertises its capability. The web push lane is in it the same way: wp
// (built from cfg.WebPush) serves routes only when that is on.
func features(cfg config.Config, st *stream.Stream, sess *session.Service, wp *webpush.Service) []feature.Feature {
	return []feature.Feature{
		sess.Feature(),
		bus.Feature(),
		memory.Feature(),
		nodes.Feature(),
		rooms.Feature(),
		approvals.Feature(cfg.Approvals),
		wp.Feature(),
		st.Feature(),
		retention.Feature(),
	}
}
