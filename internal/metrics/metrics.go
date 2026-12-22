// Package metrics holds shared counters exported on the admin /metrics endpoint.
package metrics

import (
	"fmt"
	"io"
	"sort"
	"sync"
)

// Registry is a concurrent-safe set of counters and gauges.
type Registry struct {
	mu        sync.Mutex
	active    map[string]int64
	commands  map[string]map[string]int64
	faults    map[string]map[string]int64
	generated map[string]int64
	messages  map[string]int64
	users     int64
}

// New returns an initialized Registry.
func New() *Registry {
	return &Registry{
		active:    make(map[string]int64),
		commands:  make(map[string]map[string]int64),
		faults:    make(map[string]map[string]int64),
		generated: make(map[string]int64),
		messages:  make(map[string]int64),
	}
}

func (r *Registry) IncActive(protocol string, delta int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.active[protocol] += int64(delta)
	r.mu.Unlock()
}

func (r *Registry) IncCommand(protocol, result string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	addNested(r.commands, protocol, result)
	r.mu.Unlock()
}

func (r *Registry) IncFault(protocol, kind string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	addNested(r.faults, protocol, kind)
	r.mu.Unlock()
}

func (r *Registry) IncGenerated(domain string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.generated[domain]++
	r.mu.Unlock()
}

func (r *Registry) SetUsers(n int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.users = int64(n)
	r.mu.Unlock()
}

func (r *Registry) AddMessages(folderKind string, delta int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.messages[folderKind] += int64(delta)
	r.mu.Unlock()
}

// WritePrometheus writes the Prometheus text exposition format.
func (r *Registry) WritePrometheus(w io.Writer) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	fmt.Fprintln(w, "# TYPE mailchaos_active_connections gauge")
	for _, p := range sortedKeys(r.active) {
		fmt.Fprintf(w, "mailchaos_active_connections{protocol=%q} %d\n", p, r.active[p])
	}
	fmt.Fprintln(w, "# TYPE mailchaos_commands_total counter")
	for _, p := range sortedKeys2(r.commands) {
		for _, result := range sortedKeys(r.commands[p]) {
			fmt.Fprintf(w, "mailchaos_commands_total{protocol=%q,result=%q} %d\n", p, result, r.commands[p][result])
		}
	}
	fmt.Fprintln(w, "# TYPE mailchaos_fault_injections_total counter")
	for _, p := range sortedKeys2(r.faults) {
		for _, kind := range sortedKeys(r.faults[p]) {
			fmt.Fprintf(w, "mailchaos_fault_injections_total{protocol=%q,kind=%q} %d\n", p, kind, r.faults[p][kind])
		}
	}
	fmt.Fprintln(w, "# TYPE mailchaos_generated_mails_total counter")
	for _, d := range sortedKeys(r.generated) {
		fmt.Fprintf(w, "mailchaos_generated_mails_total{domain=%q} %d\n", d, r.generated[d])
	}
	fmt.Fprintln(w, "# TYPE mailchaos_users gauge")
	fmt.Fprintf(w, "mailchaos_users %d\n", r.users)
	fmt.Fprintln(w, "# TYPE mailchaos_messages gauge")
	for _, k := range sortedKeys(r.messages) {
		fmt.Fprintf(w, "mailchaos_messages{mailbox_type=%q} %d\n", k, r.messages[k])
	}
}

func addNested(m map[string]map[string]int64, a, b string) {
	if m[a] == nil {
		m[a] = make(map[string]int64)
	}
	m[a][b]++
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeys2(m map[string]map[string]int64) []string { return sortedKeys(m) }
