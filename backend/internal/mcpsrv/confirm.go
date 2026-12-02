package mcpsrv

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Deploys and rollbacks never run on their first call. The first call returns the plan,
// what would ship, with a confirmation code; the model shows the plan to the person and
// calls again with the code once they agree. The code is derived from the plan's
// fingerprint, so a plan that changed in between gets a new code and nothing ships. The
// fingerprint itself goes to the API with the deploy, which refuses it there too if the
// changes moved while the call was on its way.

// confirmationCode is a short code for a plan: what it acts on and its fingerprint.
func confirmationCode(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])[:10]
}

// confirmIntro is what the model is told to do with a plan.
const confirmIntro = "Nothing was deployed. Show this plan to the person, in full, and ask whether to go ahead. " +
	"Only if they agree, call this tool again with the same arguments and confirmation set to the code below."
