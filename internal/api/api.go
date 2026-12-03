// Package api holds the types shared by the master, the agent and the client.
package api

// Pair names one environment of one product.
type Pair struct {
	Product     string `json:"product"`
	Environment string `json:"environment"`
}
