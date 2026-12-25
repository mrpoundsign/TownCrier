package pluginhost

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func TestCheckVersion_Minor7(t *testing.T) {
	require.Equal(t, uint32(7), HostAPIMinor)
	require.Nil(t, CheckVersion(1, 6))
	require.Nil(t, CheckVersion(1, 7))
	errNewer := CheckVersion(1, 8)
	require.NotNil(t, errNewer)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION, errNewer.GetCode())
}

func TestCheckMinTownCrierVersion(t *testing.T) {
	// Backward-compatible empty requirement or dev host always passes
	require.Nil(t, CheckMinTownCrierVersion("", "v0.4.0"))
	require.Nil(t, CheckMinTownCrierVersion("0.5.0", ""))
	require.Nil(t, CheckMinTownCrierVersion("0.5.0", "dev"))
	require.Nil(t, CheckMinTownCrierVersion("0.5.0", "v0.5.0"))
	require.Nil(t, CheckMinTownCrierVersion("v0.5.0-beta2", "0.5.0-beta2"))
	require.Nil(t, CheckMinTownCrierVersion("0.5.0-beta1", "v0.5.0-beta2"))
	require.Nil(t, CheckMinTownCrierVersion("0.5.0-beta2", "v0.5.0"))
	require.Nil(t, CheckMinTownCrierVersion("0.4.9", "v0.5.0-beta2"))

	// Host older than required fails with UNSUPPORTED_API_VERSION
	errOlder := CheckMinTownCrierVersion("0.5.0-beta2", "v0.5.0-beta1")
	require.NotNil(t, errOlder)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION, errOlder.GetCode())

	errPre := CheckMinTownCrierVersion("0.5.0", "v0.5.0-beta2")
	require.NotNil(t, errPre)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION, errPre.GetCode())

	// Invalid declared requirement returns INVALID_ARGUMENT
	errBad := CheckMinTownCrierVersion("not-a-semver", "v0.5.0-beta2")
	require.NotNil(t, errBad)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, errBad.GetCode())
}

func TestNativeDescriptor_EffectiveMinTownCrierVersion(t *testing.T) {
	require.Equal(t, "", (NativeDescriptor{}).EffectiveMinTownCrierVersion())
	require.Equal(t, "0.5.0", (NativeDescriptor{MinVersion: " 0.5.0 "}).EffectiveMinTownCrierVersion())
	require.Equal(t, "0.5.0-beta2", (NativeDescriptor{
		MinTownCrierVersion: "0.5.0-beta2",
		MinVersion:          "0.4.0",
	}).EffectiveMinTownCrierVersion())
}
