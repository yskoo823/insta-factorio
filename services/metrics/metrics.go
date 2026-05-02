package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	CreateSessionDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "create_session_duration_seconds",
			Help:    "Duration of each step in CreateSession",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"step"},
	)
)

func init() {
	prometheus.MustRegister(CreateSessionDuration)
}
