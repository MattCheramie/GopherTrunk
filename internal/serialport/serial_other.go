//go:build !linux && !darwin && !windows

package serialport

import "time"

// sysPort is never built on a system without a serial implementation.
type sysPort struct{}

func openSys(string, int) (*sysPort, error) { return nil, ErrUnsupported }

func (*sysPort) read([]byte, time.Duration) (int, error)  { return 0, ErrUnsupported }
func (*sysPort) write([]byte, time.Duration) (int, error) { return 0, ErrUnsupported }
func (*sysPort) setBaud(int) error                        { return ErrUnsupported }
func (*sysPort) setLines(_, _ *bool) error                { return ErrUnsupported }
func (*sysPort) discardInput() error                      { return ErrUnsupported }
func (*sysPort) close() error                             { return nil }

func identify(name string) Info { return Info{Name: name} }

func list() ([]Info, error) { return nil, nil }
