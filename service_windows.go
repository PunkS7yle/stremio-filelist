package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	serviceName    = "stremio-filelist"
	serviceAccount = `NT AUTHORITY\LocalService`
	// stopWaitHint is how long the service manager is told a stop may take:
	// HTTP shutdown plus the engine's wait for stopped announces, with margin.
	stopWaitHint = 30 * time.Second
)

// runMain runs the addon as a Windows service when the service manager
// started the process, so stopping the service or shutting Windows down
// goes through the clean shutdown (trackers get their "stopped" announces)
// instead of the process being killed.
func runMain(args []string) error {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return err
	}
	if !isService {
		return run(context.Background(), args)
	}
	return svc.Run(serviceName, &service{args: args})
}

type service struct{ args []string }

func (s *service) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, s.args) }()
	// PreShutdown, unlike Shutdown, lets the service take longer than the few
	// seconds Windows otherwise allows at shutdown (see installService).
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptPreShutdown}

	exit := func(err error) (bool, uint32) {
		if err != nil {
			return true, 1 // service-specific failure: recovery actions restart it
		}
		return false, 0
	}
	for {
		select {
		case err := <-done:
			return exit(err)
		case r := <-requests:
			switch r.Cmd {
			case svc.Interrogate:
				status <- r.CurrentStatus
			case svc.Stop, svc.PreShutdown, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: uint32(stopWaitHint.Milliseconds())}
				cancel()
				return exit(<-done)
			}
		}
	}
}

// serviceCommand handles "service install [addon flags...]" and "service uninstall".
func serviceCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: stremio-filelist service install [flags...] | service uninstall")
	}
	switch args[0] {
	case "install":
		if _, err := loadConfig(args[1:]); err != nil { // reject typos before registering them
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return installService(exe, args[1:])
	case "uninstall":
		return uninstallService()
	}
	return fmt.Errorf("unknown service command %q", args[0])
}

// installService creates the service, or updates it in place, to run exe with
// args as LocalService: automatic (delayed) start, restart on failure, and a
// preshutdown timeout long enough for the clean shutdown.
func installService(exe string, args []string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connecting to the service manager (run elevated): %w", err)
	}
	defer m.Disconnect()

	cfg := mgr.Config{
		DisplayName:      "Stremio FileList addon",
		Description:      "Local Stremio addon streaming FileList torrents",
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true, // after the network is up: startup fetches the LAN certificate
		ServiceStartName: serviceAccount,
	}
	s, err := m.OpenService(serviceName)
	if err == nil {
		quoted := make([]string, 0, len(args)+1)
		for _, a := range append([]string{exe}, args...) {
			quoted = append(quoted, syscall.EscapeArg(a))
		}
		current, err := s.Config()
		if err != nil {
			s.Close()
			return err
		}
		cfg.ServiceType = current.ServiceType
		cfg.ErrorControl = current.ErrorControl
		cfg.BinaryPathName = strings.Join(quoted, " ")
		err = s.UpdateConfig(cfg)
		if err != nil {
			s.Close()
			return fmt.Errorf("updating service: %w", err)
		}
	} else {
		s, err = m.CreateService(serviceName, exe, cfg, args...)
		if err != nil {
			return fmt.Errorf("creating service: %w", err)
		}
	}
	defer s.Close()

	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: time.Minute}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, uint32((24 * time.Hour).Seconds())); err != nil {
		return fmt.Errorf("setting recovery actions: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("setting recovery actions: %w", err)
	}
	info := struct{ timeoutMs uint32 }{uint32(stopWaitHint.Milliseconds())} // SERVICE_PRESHUTDOWN_INFO
	if err := windows.ChangeServiceConfig2(s.Handle, windows.SERVICE_CONFIG_PRESHUTDOWN_INFO, (*byte)(unsafe.Pointer(&info))); err != nil {
		return fmt.Errorf("setting preshutdown timeout: %w", err)
	}
	fmt.Printf("service %q installed: %s\n", serviceName, exe)
	return nil
}

func uninstallService() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connecting to the service manager (run elevated): %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return fmt.Errorf("service %q not installed", serviceName)
	}
	defer s.Close()
	return s.Delete()
}
