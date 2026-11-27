package application

import "time"

func commandTimeout(command string) time.Duration {
	if command == "refreshmembers" {
		return 5 * time.Minute
	}
	if isVisualCommand(command) || command == "countrychart" {
		return 2 * time.Minute
	}
	return 12 * time.Second
}
