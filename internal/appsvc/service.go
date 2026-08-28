package appsvc

import (
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/kardianos/service"
)

type Runner interface {
	Run(stop <-chan struct{}) error
}

type Program struct {
	runner Runner
	stopCh chan struct{}
	once   sync.Once
}

func NewProgram(runner Runner) *Program {
	return &Program{
		runner: runner,
		stopCh: make(chan struct{}),
	}
}

func (p *Program) Start(s service.Service) error {
	go func() {
		if err := p.runner.Run(p.stopCh); err != nil {
			log.Printf("service run error: %v", err)
		}
	}()
	return nil
}

func (p *Program) Stop(s service.Service) error {
	p.once.Do(func() {
		close(p.stopCh)
	})
	return nil
}

func NewServiceConfig(name, description string) *service.Config {
	return &service.Config{
		Name:        name,
		DisplayName: name,
		Description: description,
		Option: service.KeyValue{
			"Restart":           "on-success",
			"SuccessExitStatus": "0",
		},
	}
}

func RunAsService(program *Program, cfg *service.Config, svcCommand string) error {
	s, err := service.New(program, cfg)
	if err != nil {
		return fmt.Errorf("create service: %w", err)
	}

	if svcCommand != "" {
		if err := service.Control(s, svcCommand); err != nil {
			return fmt.Errorf("service command %q failed: %w", svcCommand, err)
		}
		fmt.Printf("service command %q completed\n", svcCommand)
		return nil
	}

	logger, err := s.Logger(nil)
	if err == nil {
		_ = logger.Info("starting service")
	}

	if service.Interactive() {
		go func() {
			for {
				select {
				case <-time.After(30 * time.Second):
					_, _ = fmt.Fprintln(os.Stdout, "service interactive mode running")
				case <-program.stopCh:
					return
				}
			}
		}()
	}

	if err := s.Run(); err != nil {
		return fmt.Errorf("run service: %w", err)
	}
	return nil
}
