//go:build linux && ebpf

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
	"github.com/cilium/ebpf/link"
)

// The slots of the counters map, as enum counter in probes.c has them.
const (
	counterLost uint32 = iota
	counterOtherDNS
	counterStubCalls
)

// watch says whose events the probes keep: every process's but the spike's own, or only those of
// the process tree.
type watch struct {
	all        bool
	buildPaths bool
}

// loader loads the probes. Everything it loads shares one process tree.
type loader struct {
	spec  *ebpf.CollectionSpec
	tree  *ebpf.Map
	cache *btf.Cache
}

func newLoader(w watch) (*loader, error) {
	spec, err := loadProbes()
	if err != nil {
		return nil, err
	}
	for name, value := range map[string]any{
		probesVarWatchAll:   boolByte(w.all),
		probesVarBuildPaths: boolByte(w.buildPaths),
		probesVarSelf:       treeKey(os.Getpid()),
	} {
		if err := spec.Variables[name].Set(value); err != nil {
			return nil, fmt.Errorf("set %s: %w", name, err)
		}
	}
	tree, err := ebpf.NewMap(spec.Maps[probesMapTree])
	if err != nil {
		return nil, fmt.Errorf("create the process tree: %w", err)
	}
	return &loader{spec: spec, tree: tree, cache: btf.NewCache()}, nil
}

func (l *loader) close() error {
	return l.tree.Close()
}

// add puts processes into the tree. The probes add those that they start later.
func (l *loader) add(pids ...int) error {
	for _, pid := range pids {
		if err := l.tree.Put(treeKey(pid), uint8(1)); err != nil {
			return fmt.Errorf("add a process to the tree: %w", err)
		}
	}
	return nil
}

// addTree adds a process and all that it has started. A process can start another between the look at
// /proc and the add, so it looks again until the tree holds everything it finds.
func (l *loader) addTree(root int) error {
	for {
		found, err := treeOf(root)
		if err != nil {
			return err
		}
		missing := make([]int, 0, len(found))
		for _, pid := range found {
			var member uint8
			err := l.tree.Lookup(treeKey(pid), &member)
			if errors.Is(err, ebpf.ErrKeyNotExist) {
				missing = append(missing, pid)
			} else if err != nil {
				return fmt.Errorf("look into the process tree: %w", err)
			}
		}
		if len(missing) == 0 {
			return nil
		}
		if err := l.add(missing...); err != nil {
			return err
		}
	}
}

// probe is a set of loaded programs, with what keeps them attached.
type probe struct {
	*ebpf.Collection

	links []io.Closer
}

func (p *probe) close() error {
	err := p.detach()
	p.Close()
	return err
}

// detach stops the programs, and leaves their maps to read.
func (p *probe) detach() error {
	errs := make([]error, 0, len(p.links))
	for _, l := range p.links {
		errs = append(errs, l.Close())
	}
	p.links = nil
	return errors.Join(errs...)
}

// counter adds up what every CPU counted.
func (p *probe) counter(which uint32) (uint64, error) {
	var perCPU []uint64
	if err := p.Maps[probesMapCounters].Lookup(which, &perCPU); err != nil {
		return 0, fmt.Errorf("read a counter: %w", err)
	}
	var sum uint64
	for _, n := range perCPU {
		sum += n
	}
	return sum, nil
}

// load loads the named programs and attaches the ones that trace a function.
func (l *loader) load(names ...string) (*probe, error) {
	return l.loadSpec(l.spec.Copy(), names...)
}

func (l *loader) loadSpec(spec *ebpf.CollectionSpec, names ...string) (*probe, error) {
	for name := range spec.Programs {
		if !slices.Contains(names, name) {
			delete(spec.Programs, name)
		}
	}
	coll, err := ebpf.NewCollectionWithOptions(spec, ebpf.CollectionOptions{
		MapReplacements: map[string]*ebpf.Map{probesMapTree: l.tree},
		Cache:           l.cache,
	})
	if err != nil {
		return nil, fmt.Errorf("load: %w", err)
	}
	p := &probe{Collection: coll}
	for _, name := range names {
		if coll.Programs[name].Type() != ebpf.Tracing {
			continue
		}
		attached, err := link.AttachTracing(link.TracingOptions{Program: coll.Programs[name]})
		if err != nil {
			return nil, errors.Join(fmt.Errorf("attach %s: %w", name, err), p.close())
		}
		p.links = append(p.links, attached)
	}
	return p, nil
}

// loadHook attaches the counting stub to a hook.
func (l *loader) loadHook(h hook) (*probe, error) {
	spec := l.spec.Copy()
	delete(spec.Maps, probesMapEvents)
	delete(spec.Maps, probesMapScratch)
	if h.how == packets {
		return l.loadPackets(spec)
	}
	stub := spec.Programs[probesProgStub]
	stub.AttachTo = h.fn
	stub.AttachType = h.how.attachType()
	return l.loadSpec(spec, probesProgStub)
}

func treeKey(pid int) uint32 {
	return uint32(pid) //nolint:gosec // The kernel's process IDs are positive and at most 22 bits.
}

func boolByte(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}
