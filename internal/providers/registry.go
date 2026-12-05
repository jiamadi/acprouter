package providers

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/jiamadi/acpcli/internal/backend"
	"github.com/jiamadi/acpcli/internal/providers/antigravity"
	"github.com/jiamadi/acpcli/internal/providers/claude"
	"github.com/jiamadi/acpcli/internal/providers/codex"
	"github.com/jiamadi/acpcli/internal/providers/cursor"
	"github.com/jiamadi/acpcli/internal/providers/workbuddy"
)

// Configured loads per-backend command overrides and applies the unified approval policy.
// Overrides come from ACPCLI_<BACKEND_ID>_COMMAND (JSON array); an empty approval spec defaults all backends to full.
func Configured(approval string) ([]backend.Definition, error) {
	list := []backend.Definition{claude.Definition(), codex.Definition(), cursor.Definition(), antigravity.Definition(), workbuddy.Definition()}

	explicit := map[string]bool{}
	for i := range list {
		key := "ACPCLI_" + strings.ToUpper(list[i].ID) + "_COMMAND"
		if value, ok := os.LookupEnv(key); ok {
			if err := json.Unmarshal([]byte(value), &list[i].Command); err != nil ||
				len(list[i].Command) == 0 || list[i].Command[0] == "" {
				return nil, fmt.Errorf("%s must be a JSON array starting with an executable", key)
			}
			explicit[list[i].ID] = true
		}
	}
	return applyApproval(list, approval, explicit)
}
