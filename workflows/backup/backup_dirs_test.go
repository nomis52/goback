package backup

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildBackupCommand(t *testing.T) {
	target := "goback@pbs!goback@pbs.example:8007:store"
	sources := []string{"etc.pxar:/etc", "home.pxar:/home"}

	base := "PBS_PASSWORD_FD=0 proxmox-backup-client backup etc.pxar:/etc home.pxar:/home --repository 'goback@pbs!goback@pbs.example:8007:store'"

	tests := []struct {
		name string
		mode string
		want string
	}{
		{name: "client default", mode: "", want: base},
		{name: "metadata", mode: "metadata", want: base + " --change-detection-mode=metadata"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := buildBackupCommand(target, sources, tt.mode)

			assert.Equal(t, tt.want, cmd)
			// The token must never be part of the command line.
			assert.NotContains(t, cmd, "PBS_PASSWORD=")
		})
	}
}
