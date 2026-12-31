package files

import (
	"context"
	"slices"
	"time"
)

// Poller periodically checks file fingerprints, recomputing the path set on every tick
type Poller struct {
	paths    func() ([]string, error)
	initial  []Fingerprint
	interval time.Duration
	onChange func() error
	onError  func(error)
}

// NewPoller creates a watcher over a dynamic set of files
func NewPoller(paths func() ([]string, error), initial []Fingerprint, interval time.Duration, onChange func() error, onError func(error)) *Poller {
	if interval <= 0 {
		interval = DefaultWatchInterval
	}

	return &Poller{
		paths:    paths,
		initial:  initial,
		interval: interval,
		onChange: onChange,
		onError:  onError,
	}
}

func (p *Poller) Run(ctx context.Context) {
	if p.paths == nil || p.onChange == nil {
		return
	}

	current := p.initial
	if current == nil {
		snapshot, err := p.fingerprints()
		if err != nil {
			p.report(err)
		}

		current = snapshot
	}

	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			next, err := p.fingerprints()
			if err != nil {
				p.report(err)

				continue
			}

			if EqualFingerprints(next, current) {
				continue
			}

			if err := p.onChange(); err != nil {
				continue
			}

			current = next
		}
	}
}

func (p *Poller) fingerprints() ([]Fingerprint, error) {
	paths, err := p.paths()
	if err != nil {
		return nil, err
	}

	return FingerprintsOf(paths...)
}

func (p *Poller) report(err error) {
	if p.onError != nil {
		p.onError(err)
	}
}

func EqualFingerprints(a, b []Fingerprint) bool {
	return slices.Equal(a, b)
}
