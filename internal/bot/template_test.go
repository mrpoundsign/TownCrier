package bot

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInterpolateSinglePassAndLookups(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.SetGlobalVar("counter", "int", "42", false))
	require.NoError(t, st.SetGlobalVar("phase", "string", "boss", true))
	require.NoError(t, st.SetUserVar("twitch", "u1", "lurkCount", "int", "7"))

	tc := TemplateContext{
		Args: map[string]string{
			"user":     "alice",
			"rawInput": "%global.counter% shouldn't re-expand",
			"arg0":     "hello",
		},
		Platform: "twitch",
		UserID:   "u1",
		Store:    st,
	}

	out := Interpolate("Hi %user% (%arg0%), count=%global.counter%, phase=%global.phase%, lurk=%user.lurkCount%, roll=%random(5,5)%, pick=%pick(only)% | %rawInput%", tc)
	require.Equal(t, "Hi alice (hello), count=42, phase=boss, lurk=7, roll=5, pick=only | %global.counter% shouldn't re-expand", out)

	// Unclosed or unknown tokens stay literal
	require.Equal(t, "100% legit %nope", Interpolate("100% legit %nope", tc))
}

func TestInterpolateOBSTokensSinglePass(t *testing.T) {
	obsCtx := TemplateContext{
		Args: map[string]string{"user": "alice"},
		LookupOBS: func(key string) (string, bool) {
			switch key {
			case "scene":
				return "Enhance %user%", true
			case "previous_scene":
				return "Main", true
			case "preview_scene":
				return "BRB", true
			case "connected":
				return "true", true
			default:
				return "", false
			}
		},
	}

	got := Interpolate("cur=%obs.scene%|alt=%obsScene%|prev=%obs.previousScene%|pre=%obs.previewScene%|conn=%obs.connected%", obsCtx)
	require.Equal(t, "cur=Enhance %user%|alt=Enhance %user%|prev=Main|pre=BRB|conn=true", got)
}

func TestInterpolateSessionAndActionTokens(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.SetGlobalVar("total", "int", "99", false))
	require.NoError(t, st.SetGlobalVar("deaths", "int", "3", true))

	tc := TemplateContext{
		Store: st,
		ActionVars: map[string]string{
			"localMsg": "hi %global.total%",
			"step":     "2",
		},
	}

	out := Interpolate("g=%global.total% s=%session.deaths% a=%action.step% l=%local.localMsg% miss=%action.missing%", tc)
	require.Equal(t, "g=99 s=3 a=2 l=hi %global.total% miss=", out)
}

func TestInterpolateListAccessors(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.SetGlobalVar("vip_shoutouts", "list", `["GZClayground","FriendTwo"]`, false))
	require.NoError(t, st.SetGlobalVar("shouted_out", "list", `["GZClayground"]`, true))
	require.NoError(t, st.SetUserVar("twitch", "u1", "notes", "list", `["first","second"]`))

	tc := TemplateContext{
		Store:    st,
		Platform: "twitch",
		UserID:   "u1",
		ActionVars: map[string]string{
			"picks": `["onlyOne"]`,
		},
	}

	got := Interpolate(
		"gc=%global.vip_shoutouts.count%|gl=%global.vip_shoutouts.length%|gj=%global.vip_shoutouts.join%|g0=%global.vip_shoutouts[0]%|g1=%global.vip_shoutouts[1]%|goob=%global.vip_shoutouts[99]%|sc=%session.shouted_out.count%|ar=%action.picks.random%|uc=%user.notes.count%|uj=%user.notes.join%|miss=%session.missing.count%",
		tc,
	)
	require.Equal(t, "gc=2|gl=2|gj=GZClayground, FriendTwo|g0=GZClayground|g1=FriendTwo|goob=|sc=1|ar=onlyOne|uc=2|uj=first, second|miss=0", got)
}

func TestInterpolateChannelInfoTokens(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.SetUserVar("twitch", "u1", "game", "string", "Custom Stored Game"))

	var lookupCalls []string
	tc := TemplateContext{
		Store:    st,
		Platform: "twitch",
		UserID:   "u1",
		LookupChannelInfo: func(subject, field string) (string, bool) {
			lookupCalls = append(lookupCalls, subject+":"+field)
			switch subject + "." + field {
			case "user.streamTitle":
				return "Title with %global.nope%", true
			case "user.category":
				return "Just Chatting", true
			case "targetUser.streamTitle":
				return "Target Title", true
			case "targetUser.category":
				return "Retro", true
			default:
				return "", false
			}
		},
	}

	got := Interpolate(
		"ut=%user.streamTitle%|uc=%user.category%|tt=%targetUser.streamTitle%|tc=%targetUser.category%|ug=%user.game%",
		tc,
	)
	require.Equal(t, "ut=Title with %global.nope%|uc=Just Chatting|tt=Target Title|tc=Retro|ug=Custom Stored Game", got)
	require.Equal(t, []string{
		"user:streamTitle",
		"user:category",
		"targetUser:streamTitle",
		"targetUser:category",
	}, lookupCalls)
}

func TestInterpolateTildeGlobalsDateTimeAndCurrentScene(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.SetGlobalVar("deaths", "int", "7", false))
	require.NoError(t, st.SetGlobalVar("streak", "string", "boss~raw~%user%", true))
	require.NoError(t, st.SetGlobalVar("vips", "list", `["Alice","Bob"]`, false))

	fixed := time.Date(2026, 4, 24, 15, 4, 5, 0, time.FixedZone("UTC-7", -7*3600))
	tc := TemplateContext{
		Args: map[string]string{
			"user":     "alice",
			"rawInput": "~deaths~ should stay literal",
		},
		Store:   st,
		NowFunc: func() time.Time { return fixed },
		LookupOBS: func(key string) (string, bool) {
			switch key {
			case "scene":
				return "Gameplay", true
			case "previous_scene":
				return "Starting", true
			default:
				return "", false
			}
		},
	}

	got := Interpolate(
		"d=~deaths~ s=~streak~ vip0=~vips[0]~ lit=~unknown~ sp=~not a global~ | %rawInput% | dt=%date% fmt=%date:yyyy-MM-dd% t=%time% tf=%time:HH:mm:ss% lt=%longtime% ut=%unixtime% fdt=%filedatetime% ud=%utcdate% udf=%utcdate:yyyy-MM-dd% utm=%utctime% utf=%utctime:HH:mm% | sc=%currentScene% prev=%previousScene%",
		tc,
	)
	want := "d=7 s=boss~raw~%user% vip0=Alice lit=~unknown~ sp=~not a global~ | ~deaths~ should stay literal | dt=2026/04/24 fmt=2026-04-24 t=15:04 tf=15:04:05 lt=15:04:05 ut=1777068245 fdt=2026-04-24_15-04-05 ud=2026/04/24 udf=2026-04-24 utm=22:04 utf=22:04 | sc=Gameplay prev=Starting"
	require.Equal(t, want, got)

	// Unpaired '%' or '~' must not abort scanning subsequent tokens.
	require.Equal(t, "50% 7 and ~alice", Interpolate("50% ~deaths~ and ~%user%", tc))
}
