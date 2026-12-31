package main

import (
	"errors"
	"os"
	"os/exec"
)

func elevated() bool { return os.Geteuid() == 0 }

func elevate(exe string, args []string) error {
	cmd := exec.Command("/usr/bin/pkexec", exe, "--apply", args[0], args[1])
	cmd.Dir = "/"
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 126 || exit.ExitCode() == 127) {
		return cancelled
	}
	return err
}
