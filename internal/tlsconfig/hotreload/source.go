package hotreload

import (
	"context"
	"crypto/tls"
	"time"

	"kretto-mcp/internal/files"
	"kretto-mcp/internal/tlsconfig"
	"kretto-mcp/log"
)

// Options are the source parameters
type Options struct {
	// Name is the material name in log messages ("Redis TLS", "OTLP TLS")
	Name string

	// Component is the component name used by the log
	Component string

	// CAFile, CertFile and KeyFile are the material files being watched
	CAFile   string
	CertFile string
	KeyFile  string

	// Interval is the change check period; <=0 means files.DefaultWatchInterval
	Interval time.Duration
}

// Source yields the current TLS material from files
type Source struct {
	store *tlsconfig.Store

	caFile   string
	certFile string
	keyFile  string

	interval time.Duration

	name      string
	component string
}

// NewSource creates a source over the loaded material and returns nil when there is nothing
// to rotate: no CA pool (system roots) and no client certificate, so the connections use the
// static config
func NewSource(material tlsconfig.Material, opts Options) *Source {
	if material.RootCAs == nil && material.Certificate == nil {
		return nil
	}

	interval := opts.Interval
	if interval <= 0 {
		interval = files.DefaultWatchInterval
	}

	return &Source{
		store:     tlsconfig.NewStore(material),
		caFile:    opts.CAFile,
		certFile:  opts.CertFile,
		keyFile:   opts.KeyFile,
		interval:  interval,
		name:      opts.Name,
		component: opts.Component,
	}
}

// Get yields the current material
func (s *Source) Get() (tlsconfig.Material, bool) {
	if s == nil || s.store == nil {
		return tlsconfig.Material{}, false
	}

	return s.store.Get()
}

// TLSConfig builds the hot *tls.Config
func (s *Source) TLSConfig(opts tlsconfig.Options) *tls.Config {
	if s == nil {
		return nil
	}

	return tlsconfig.NewHot(opts, s.Get)
}

// Reload re-reads the material from the files
func (s *Source) Reload(ctx context.Context, logger log.Logger) error {
	if s == nil || s.store == nil {
		return nil
	}

	material, err := tlsconfig.LoadFromFiles(s.caFile, s.certFile, s.keyFile)
	if err != nil {
		return err
	}

	s.store.Set(material)

	if logger != nil {
		logger.InfowCtx(ctx, s.component, s.name+" material reloaded", "ca_file", s.caFile, "cert_file", s.certFile)
	}

	return nil
}

// Run re-reads the material when the files change, until the context is cancelled
func (s *Source) Run(ctx context.Context, logger log.Logger) {
	if s == nil || s.store == nil {
		return
	}

	// failures counts consecutive failed reloads
	failures := 0

	onChange := func() error {
		err := s.Reload(ctx, logger)

		switch {
		case err == nil:
			if failures > 0 && logger != nil {
				logger.InfowCtx(ctx, s.component, s.name+" material reloaded after failed attempts", "failed_attempts", failures)
			}

			failures = 0

			return nil

		case failures == 0:
			if logger != nil {
				logger.WarnwCtx(ctx, s.component, "Failed to reload "+s.name+" material, will retry", "error", err)
			}
		}

		failures++

		return err
	}

	onError := func(err error) {
		if logger != nil {
			logger.WarnwCtx(ctx, s.component, "Failed to check "+s.name+" files", "error", err)
		}
	}

	files.NewWatcher([]string{s.caFile, s.certFile, s.keyFile}, s.interval, onChange, onError).Run(ctx)

	if logger != nil {
		logger.DebugwCtx(ctx, s.component, s.name+" files monitor stopped")
	}
}
