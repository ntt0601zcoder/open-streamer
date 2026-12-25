package soak_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestSeverityText(t *testing.T) {
	require.Less(t, soak.SeverityNone, soak.S3)
	require.Less(t, soak.S3, soak.S2)
	require.Less(t, soak.S2, soak.S1)
	for text, sev := range map[string]soak.Severity{"none": soak.SeverityNone, "S3": soak.S3, "S2": soak.S2, "S1": soak.S1} {
		require.Equal(t, text, sev.String())
		b, err := json.Marshal(sev)
		require.NoError(t, err)
		require.JSONEq(t, `"`+text+`"`, string(b))
		var back soak.Severity
		require.NoError(t, json.Unmarshal(b, &back))
		require.Equal(t, sev, back)
		parsed, err := soak.ParseSeverity(text)
		require.NoError(t, err)
		require.Equal(t, sev, parsed)
	}
	require.Equal(t, "Severity(9)", soak.Severity(9).String())
	_, err := json.Marshal(soak.Severity(9))
	require.Error(t, err)
	_, err = soak.ParseSeverity("s1-typed")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "s1-typed")
	var s soak.Severity
	require.Error(t, json.Unmarshal([]byte(`"S4"`), &s))
}
