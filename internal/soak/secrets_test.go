package soak_test

import (
	"encoding/base64"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestSecretsList(t *testing.T) {
	var s soak.Secrets
	var values []string
	set := func(v reflect.Value, name string) {
		v.SetString("value-of-" + name)
		values = append(values, v.String())
	}
	v := reflect.ValueOf(&s).Elem()
	for i := range v.NumField() {
		name := v.Type().Field(i).Name
		if v.Field(i).Kind() == reflect.Struct { // a user
			set(v.Field(i).FieldByName("Password"), name)
			continue
		}
		set(v.Field(i), name)
	}
	require.Contains(t, values, s.PolicySecret)
	values = append(values, base64.StdEncoding.EncodeToString([]byte("soak-mtx:"+s.MTXReadPass)))
	require.ElementsMatch(t, values, s.List())
	require.Equal(t, []string{s.SRTInPassphrase}, s.SourceArgs())
}
