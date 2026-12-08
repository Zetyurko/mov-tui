package downloader

import (
	"context"
	"errors"

	"github.com/Zetyurko/mov-tui/internal/domain"
)

// ErrNotImplemented is returned by the v1 downloader stub. Full ffmpeg queue support is planned for v1.1.
var ErrNotImplemented = errors.New("offline downloads are scheduled for v1.1")

// JobStatus describes a queued or active download job.
type JobStatus struct {
	ID         string
	Title      string
	OutputPath string
	Percent    float64
	Speed      string
	State      string
	Err        error
}

// Downloader defines the v1.1 offline download interface.
type Downloader interface {
	Enqueue(ctx context.Context, title string, src domain.StreamSource, outPath string) (string, error)
	Cancel(jobID string) error
	List() []JobStatus
}

// StubDownloader is the v1 no-op implementation.
type StubDownloader struct{}

func NewStub() *StubDownloader { return &StubDownloader{} }

func (s *StubDownloader) Enqueue(context.Context, string, domain.StreamSource, string) (string, error) {
	return "", ErrNotImplemented
}

func (s *StubDownloader) Cancel(string) error { return ErrNotImplemented }

func (s *StubDownloader) List() []JobStatus { return nil }
