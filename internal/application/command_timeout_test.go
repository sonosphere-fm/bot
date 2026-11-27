package application

import (
	"testing"
	"time"
)

func TestChartCommandDeadlineAllowsRendering(t *testing.T) {
	for _, command := range []string{"chart", "artistchart"} {
		if commandTimeout(command) <= 90*time.Second {
			t.Errorf("%s handler expires before chart rendering", command)
		}
	}
}
