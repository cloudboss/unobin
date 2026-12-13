package runtime

import (
	"context"

	"github.com/cloudboss/unobin/pkg/sdk/encrypt"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// SealPlan encodes p and seals the body in the shared state.Envelope,
// ready for atomic write. The envelope records the encrypter's own
// description, whether the operator wrote an encryption block or the
// resolver chose a default.
func SealPlan(ctx context.Context, p *Plan, enc encrypt.Encrypter) ([]byte, error) {
	body, err := EncodePlan(p)
	if err != nil {
		return nil, err
	}
	return state.Seal(ctx, body, state.PayloadTypePlan, enc)
}

// OpenPlan opens a sealed plan envelope and returns its inner PlanFile.
// resolveEnc builds an encrypter from the envelope's ref; pass a function
// that consults the caller's resolver chain. resolveEnc receives nil when
// the envelope has no encrypter ref. A plan file may name its own
// encrypter because the decrypted content is exactly what apply executes,
// so the ref grants the file no authority its content does not already
// have.
func OpenPlan(
	ctx context.Context,
	b []byte,
	resolveEnc func(context.Context, *StateRef) (encrypt.Encrypter, error),
) (*PlanFile, error) {
	body, err := state.Open(ctx, b, state.PayloadTypePlan, resolveEnc)
	if err != nil {
		return nil, err
	}
	return DecodePlan(body)
}
