package runtime

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestDurableProjectionSeparatesPublicTemporaryAndPending(t *testing.T) {
	origin := lookupOrigin{address: "data-source.session", binding: "example.lookup"}
	secret, err := newEvaluatedValue("secret-token-value")
	require.NoError(t, err)
	secret = secret.withOrigins(origin)

	region, err := newEvaluatedValue("east")
	require.NoError(t, err)
	choose, err := newEvaluatedValue(true)
	require.NoError(t, err)

	inputs := objectEvaluatedValue(map[string]*evaluatedValue{
		"secret": secret, "region": region, "choose": choose,
	})
	scope, exprs, _ := evalTestFixture(t, inputs)
	scope.nonpersistentLookups = map[string]bool{"data-source.session": true}

	t.Run("conditional merge keeps public sibling and omits temporary sibling", func(t *testing.T) {
		val, err := evaluate(exprs["conditional-merge"], scope)
		require.NoError(t, err)
		proj, err := durableProjection(val)
		require.NoError(t, err)
		require.Equal(t, state.Projection{
			Kind: state.ProjectionObject,
			Members: map[string]state.Projection{
				"name":  {Kind: state.ProjectionKnown, Type: "string", Value: "east"},
				"token": {Kind: state.ProjectionTemporary},
			},
		}, proj)

		// Rotating the temporary token keeps projections equal.
		rotatedSecret, err := newEvaluatedValue("rotated-secret-value")
		require.NoError(t, err)
		rotatedInputs := objectEvaluatedValue(map[string]*evaluatedValue{
			"secret": rotatedSecret.withOrigins(origin), "region": region, "choose": choose,
		})
		rotatedScope, rotatedExprs, _ := evalTestFixture(t, rotatedInputs)
		rotatedVal, err := evaluate(rotatedExprs["conditional-merge"], rotatedScope)
		require.NoError(t, err)
		rotatedProj, err := durableProjection(rotatedVal)
		require.NoError(t, err)
		require.NoError(t, state.CompareProjections(proj, rotatedProj))

		// Changing the public sibling fails comparison.
		west, err := newEvaluatedValue("west")
		require.NoError(t, err)
		westInputs := objectEvaluatedValue(map[string]*evaluatedValue{
			"secret": rotatedSecret.withOrigins(origin), "region": west, "choose": choose,
		})
		westScope, westExprs, _ := evalTestFixture(t, westInputs)
		westVal, err := evaluate(westExprs["conditional-merge"], westScope)
		require.NoError(t, err)
		westProj, err := durableProjection(westVal)
		require.NoError(t, err)
		require.ErrorContains(t, state.CompareProjections(proj, westProj), "public value changed")
	})

	t.Run("pending conditional with unsaved branch allows both classifications", func(t *testing.T) {
		val, err := evaluate(exprs["pending-cond"], scope)
		require.NoError(t, err)
		proj, err := durableProjection(val)
		require.NoError(t, err)
		require.Equal(t, state.ProjectionPending, proj.Kind)
		require.Equal(t, []state.Classification{
			state.ClassificationPublic, state.ClassificationTemporary,
		}, proj.Allowed)
		require.Equal(
			t, []state.Prerequisite{{Address: "resource.service.ready"}}, proj.Prerequisites,
		)
	})

	t.Run("eager evalPrereq projects as pending until upstream completes", func(t *testing.T) {
		val, err := evaluate(exprs["pending-merge-domain-selected"], scope)
		require.NoError(t, err)
		proj, err := durableProjection(val)
		require.NoError(t, err)
		require.Equal(t, state.ProjectionPending, proj.Kind)
		require.Equal(t, []state.Classification{state.ClassificationPublic}, proj.Allowed)
		require.Equal(
			t, []state.Prerequisite{{Address: "resource.pending"}}, proj.Prerequisites,
		)
	})
}
