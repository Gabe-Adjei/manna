// Package core holds the scheduling algorithm: filtering, scoring, gang
// placement, fair share and preemption. It must never import Kubernetes
// packages, so the same code runs in the cluster, the simulator and the browser.
package core
