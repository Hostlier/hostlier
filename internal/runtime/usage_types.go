package runtime

// podMetricsList represents the namespaced metrics API response without Kubernetes client dependencies.
type podMetricsList struct {
	Items []podMetrics `json:"items"`
}

// podMetrics contains per-container resource usage and the sampled pod identity.
type podMetrics struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Timestamp  string             `json:"timestamp"`
	Containers []containerMetrics `json:"containers"`
}

// containerMetrics uses native Kubernetes quantity strings for CPU and working memory.
type containerMetrics struct {
	Usage map[string]string `json:"usage"`
}
