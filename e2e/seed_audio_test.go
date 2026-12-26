package e2e

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/router"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	seedModel      = "doubao-seed-audio-1-5-261128"
	seedEndpoint   = "/api/v3/contents/generations"
	speechEndpoint = "/v1/audio/speech"
	seedToken      = "testseedclient"
	seedPrice      = `u("audio_type") == "video_reference" ? tier("video_reference", u("seconds") * 6 / 60) : u("audio_type") == "dubbing" ? tier("dubbing", u("seconds") * 4 / 60) : u("audio_type") == "separation" ? tier("separation", u("seconds") * 0.35 / 60) : tier("generation", u("seconds") * 1 / 60)`
)

type failedDelivery struct{ http.ResponseWriter }

func (failedDelivery) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type seedGateway struct {
	failDelivery      atomic.Bool
	gateway           *httptest.Server
	user              model.User
	token             model.Token
	ark, chat, speech model.Channel
	active            atomic.Int32
}

func newSeedGateway(t *testing.T, handler http.Handler) *seedGateway {
	t.Helper()
	oldDB, oldLog := model.DB, model.LOG_DB
	mainDB, logDB := common.MainDatabaseType(), common.LogDatabaseType()
	master, redis, cache, batch, log := common.IsMasterNode, common.RedisEnabled, common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.LogConsumeEnabled
	path, unit, count, retries := common.SQLitePath, common.QuotaPerUnit, constant.CountToken, common.RetryTimes
	saved := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(k, v string) error { saved[k] = v; return nil }))
	t.Cleanup(func() {
		require.NoError(t, model.CloseDB())
		model.DB, model.LOG_DB = oldDB, oldLog
		common.SetDatabaseTypes(mainDB, logDB)
		common.IsMasterNode, common.RedisEnabled, common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.LogConsumeEnabled = master, redis, cache, batch, log
		common.SQLitePath, common.QuotaPerUnit, constant.CountToken, common.RetryTimes = path, unit, count, retries
		require.NoError(t, config.GlobalConfig.LoadFromDB(saved))
	})
	common.IsMasterNode, common.RedisEnabled, common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.LogConsumeEnabled = true, false, true, false, true
	common.SQLitePath, common.QuotaPerUnit, constant.CountToken, common.RetryTimes = t.TempDir()+"/relay.db", 600000, true, 0
	t.Setenv("SQL_DSN", "local")
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitDB())
	require.NoError(t, model.InitLogDB())
	require.NoError(t, i18n.Init())
	ratio_setting.InitRatioSettings()
	service.InitHttpClient()
	prices, err := common.Marshal(map[string]string{"voice-pro": seedPrice, seedModel: `tier("direct", u("seconds") * 2 / 60)`, "gpt-4o-mini": `tier("chat", p * 5 + c * 10)`, "tts-1": `tier("speech", p * 5 + ao * 20)`})
	require.NoError(t, err)
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode": `{"` + seedModel + `":"tiered_expr","voice-pro":"tiered_expr","gpt-4o-mini":"tiered_expr","tts-1":"tiered_expr"}`,
		"billing_setting.billing_expr": string(prices),
	}))
	operation_setting.GetQuotaSetting().TrustQuotaUSD = 0
	h := &seedGateway{}
	h.user = model.User{Username: "seed-test", Status: common.UserStatusEnabled, Group: "default", Quota: 100_000_000}
	require.NoError(t, model.DB.Create(&h.user).Error)
	h.token = model.Token{UserId: h.user.Id, Key: seedToken, Status: common.TokenStatusEnabled, ExpiredTime: -1, RemainQuota: h.user.Quota, Group: "default"}
	require.NoError(t, model.DB.Create(&h.token).Error)
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)
	fetch := system_setting.GetFetchSetting()
	fetch.AllowPrivateIp = true
	fetch.IpFilterMode = true
	fetch.IpList = []string{"127.0.0.1"}
	fetch.AllowedPorts = []string{strings.Split(upstream.URL, ":")[2]}
	mapping := `{"voice-pro":"voice-internal","voice-internal":"` + seedModel + `"}`
	h.ark = model.Channel{Type: constant.ChannelTypeVolcEngine, Key: "ark-test", Models: "voice-pro", ModelMapping: &mapping}
	h.chat = model.Channel{Type: constant.ChannelTypeOpenAI, Key: "chat-test", Models: "gpt-4o-mini"}
	h.speech = model.Channel{Type: constant.ChannelTypeOpenAI, Key: "speech-test", Models: "tts-1"}
	for _, ch := range []*model.Channel{&h.ark, &h.chat, &h.speech} {
		ch.BaseURL, ch.Status, ch.Group, ch.Name = &upstream.URL, common.ChannelStatusEnabled, "default", ch.Models
		require.NoError(t, ch.Insert())
	}
	model.InitChannelCache()
	engine := gin.New()
	engine.Use(middleware.RequestId())
	router.SetRelayRouter(engine)
	h.gateway = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.active.Add(1)
		defer h.active.Add(-1)
		if h.failDelivery.Load() {
			w = failedDelivery{w}
		}
		engine.ServeHTTP(w, r)
	}))
	t.Cleanup(h.gateway.Close)
	return h
}

type seedBalance struct{ wallet, token, used, channel, logs int }

func (h *seedGateway) balance(t *testing.T, ch model.Channel) seedBalance {
	t.Helper()
	var u model.User
	var token model.Token
	var channel model.Channel
	var logs int64
	require.NoError(t, model.DB.First(&u, h.user.Id).Error)
	require.NoError(t, model.DB.First(&token, h.token.Id).Error)
	require.NoError(t, model.DB.First(&channel, ch.Id).Error)
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&logs).Error)
	return seedBalance{u.Quota, token.RemainQuota, u.UsedQuota, int(channel.UsedQuota), int(logs)}
}

func (h *seedGateway) post(t *testing.T, path, body, key string) (int, string, string) {
	t.Helper()
	contentType := gin.MIMEJSON
	if path == "/v1/audio/translations" || path == "/v1/audio/transcriptions" {
		var form strings.Builder
		writer := multipart.NewWriter(&form)
		require.NoError(t, writer.WriteField("model", "whisper-1"))
		file, err := writer.CreateFormFile("file", "speech.wav")
		require.NoError(t, err)
		_, err = io.WriteString(file, body)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		body = form.String()
		contentType = writer.FormDataContentType()
	}
	req, err := http.NewRequest(http.MethodPost, h.gateway.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", contentType)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := h.gateway.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return h.active.Load() == 0 && gopool.WorkerCount() == 0 }, 5*time.Second, time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, service.WaitBillingRefunds(ctx))
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(data)
}

// Chat and Speech expectations were captured on main d59561fd6.
func TestSeedAudioE2E(t *testing.T) {
	const chatReply = `{"id":"chatcmpl-test","object":"chat.completion","model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":2000,"total_tokens":3000}}`
	const wav = "RIFF\x26\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\xbb\x00\x00\x00\x77\x01\x00\x02\x00\x10\x00data\x02\x00\x00\x00\x00\x00"
	const reply = `{"id":"ark-response","model":"` + seedModel + `","content":{"audios":[{"url":"http://HOST/file.wav?signature=private"}],"subtitles":[{"url":"http://HOST/words","format":"srt"}]},"usage":{"duration_ms":25080,"final_duration_ms":24990},"extension":true}`
	pcm := strings.Repeat("\x01\x00", 24000)
	type observed struct {
		path, auth, body, host string
		wallet, token          int
	}
	calls := make(chan observed, 10)
	h := newSeedGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var user model.User
		var token model.Token
		assert.NoError(t, model.DB.First(&user).Error)
		assert.NoError(t, model.DB.First(&token).Error)
		calls <- observed{r.Method + " " + r.URL.Path, r.Header.Get("Authorization"), string(body), r.Host, user.Quota, token.RemainQuota}
		switch r.URL.Path {
		case seedEndpoint:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, strings.ReplaceAll(reply, "HOST", r.Host))
		case "/file.wav":
			w.Header().Set("Content-Type", "audio/wav")
			io.WriteString(w, wav)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, chatReply)
		case speechEndpoint:
			w.Header().Set("Content-Type", "audio/pcm")
			io.WriteString(w, pcm)
		default:
			http.NotFound(w, r)
		}
	}))
	for _, tc := range []struct {
		name, path, body                    string
		channel                             model.Channel
		reserve, charge, prompt, completion int
	}{
		{"SeedAudioSpeech", speechEndpoint, `{"model":"voice-pro","input":"hello"}`, h.ark, 3600000, 250800, 0, 0},
		{"SeedAudioNative", seedEndpoint, `{"model":"voice-pro","content":[{"type":"text","text":"hello"}],"include":["subtitles.srt"]}`, h.ark, 3600000, 250800, 0, 0},
		{"ChatRegression", "/v1/chat/completions", `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hello"}],"stream":false}`, h.chat, 27, 15000, 1000, 2000},
		{"SpeechRegression", speechEndpoint, `{"model":"tts-1","voice":"alloy","input":"hello","response_format":"pcm","speed":1.25}`, h.speech, 15, 219, 5, 17},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := h.balance(t, tc.channel)
			status, mime, body := h.post(t, tc.path, tc.body, seedToken)
			require.Equal(t, 200, status, body)
			expectedPath, expectedModel, n := tc.path, tc.channel.Models, 1
			if tc.channel.Id == h.ark.Id {
				expectedPath, expectedModel = seedEndpoint, seedModel
			}
			if tc.name == "SeedAudioSpeech" {
				n++
			}
			require.Len(t, calls, n)
			got := <-calls
			assert.Equal(t, "POST "+expectedPath, got.path)
			assert.True(t, got.auth == "Bearer "+tc.channel.Key)
			assert.Equal(t, expectedModel, gjson.Get(got.body, "model").String())
			switch tc.name {
			case "SeedAudioSpeech", "SeedAudioNative":
				assert.JSONEq(t, `[{"type":"text","text":"hello"}]`, gjson.Get(got.body, "content").Raw)
				assert.False(t, gjson.Get(got.body, "audio_config").Exists())
				assert.False(t, gjson.Get(got.body, "watermark").Exists())
				if tc.name == "SeedAudioSpeech" {
					file := <-calls
					assert.Equal(t, "GET /file.wav", file.path)
					assert.Empty(t, file.auth)
					assert.Equal(t, "audio/wav", mime)
					assert.Equal(t, wav, body)
				} else {
					assert.JSONEq(t, strings.ReplaceAll(reply, "HOST", got.host), body)
					assert.Equal(t, "subtitles.srt", gjson.Get(got.body, "include.0").String())
				}
			case "ChatRegression":
				assert.JSONEq(t, gjson.Get(tc.body, "messages").Raw, gjson.Get(got.body, "messages").Raw)
				assert.Equal(t, "hi", gjson.Get(body, "choices.0.message.content").String())
				assert.JSONEq(t, gjson.Get(chatReply, "usage").Raw, gjson.Get(body, "usage").Raw)
			case "SpeechRegression":
				assert.JSONEq(t, tc.body, got.body)
				assert.Equal(t, "audio/pcm", mime)
				assert.Equal(t, pcm, body)
			}
			after := h.balance(t, tc.channel)
			t.Logf("reserved %d, charged %d, refund delta %d", before.wallet-got.wallet, before.wallet-after.wallet, after.wallet-got.wallet)
			assert.Equal(t, tc.reserve, before.wallet-got.wallet)
			assert.Equal(t, tc.reserve, before.token-got.token)
			assert.Equal(t, seedBalance{before.wallet - tc.charge, before.token - tc.charge, before.used + tc.charge, before.channel + tc.charge, before.logs + 1}, after)
			var log model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Last(&log).Error)
			assert.Equal(t, tc.charge, log.Quota)
			assert.Equal(t, tc.channel.Models, log.ModelName)
			assert.Equal(t, tc.channel.Id, log.ChannelId)
			assert.Equal(t, tc.prompt, log.PromptTokens)
			assert.Equal(t, tc.completion, log.CompletionTokens)
			if tc.channel.Id == h.ark.Id {
				assert.Equal(t, "generation", gjson.Get(log.Other, "usage_facts.audio_type").String())
				assert.Equal(t, 25.08, gjson.Get(log.Other, "usage_facts.seconds").Float())
				assert.Equal(t, int64(360), gjson.Get(log.Other, "estimated_seconds").Int())
				assert.NotContains(t, log.Other, "signature")
				assert.NotContains(t, log.Other, h.ark.Key)
			} else {
				assert.False(t, gjson.Get(log.Other, "usage_facts").Exists())
			}
		})
	}
}

func TestSeedAudioPricing(t *testing.T) {
	h := newSeedGateway(t, http.NotFoundHandler())
	saved := common.OptionMap
	common.OptionMap = map[string]string{}
	t.Cleanup(func() { common.OptionMap = saved; model.InvalidatePricingCache() })
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		var version string
		require.NoError(t, model.DB.Raw("SELECT sqlite_version()").Scan(&version).Error)
		t.Logf("SQLite %s", version)
	}
	require.NoError(t, model.DB.Create(&model.Option{Key: "ModelRatio", Value: `{"voice-pro":2}`}).Error)
	for _, name := range []string{seedModel, "voice-pro"} {
		snap, err := model.GetModelPricingSnapshot([]string{name})
		require.NoError(t, err)
		require.Len(t, snap.Entries, 1)
		entry := snap.Entries[0]
		require.Equal(t, []string{"generation", "video_reference", "dubbing", "separation"}, entry.UsageSchema["audio_type"].Enum)
		assert.Equal(t, "second", entry.UsageSchema["seconds"].Unit)
		assert.NotContains(t, entry.Effective, "billing_setting.billing_expr")
		if name == "voice-pro" {
			assert.Equal(t, 2.0, entry.Configured["ModelRatio"])
			assert.NotContains(t, entry.Effective, "ModelRatio")
		}
		for _, expr := range []string{`u("unknown")`, `u("seconds") + p`, `u("seconds") * -1`, `u("seconds") == 2 ? -1 : 0`, `u("audio_type") == "cheap" ? 0 : u("seconds")`, `p * 5`} {
			_, err = model.PreviewModelPricing(name, model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expr})
			assert.Error(t, err, expr)
		}
		_, err = model.PreviewModelPricing(name, model.PricingValues{"ModelRatio": 1.0})
		assert.Error(t, err)
		draft := model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": seedPrice}
		preview, err := model.PreviewModelPricing(name, draft)
		require.NoError(t, err)
		assert.Equal(t, seedPrice, preview["billing_setting.billing_expr"])
		require.NoError(t, model.UpdateModelPricing([]model.ModelPricingChange{{ModelName: name, ExpectedVersion: entry.Version, Pricing: draft}}))
		snap, err = model.GetModelPricingSnapshot([]string{name})
		require.NoError(t, err)
		assert.Equal(t, seedPrice, snap.Entries[0].Effective["billing_setting.billing_expr"])
	}
	var published bool
	for _, price := range model.GetPricing() {
		if price.ModelName == h.ark.Models {
			published = true
			assert.Equal(t, seedPrice, price.BillingExpr)
			assert.Len(t, price.BillingUsageExamples, 4)
			assert.Equal(t, "second", price.BillingUsageSchema["seconds"].Unit)
		}
	}
	assert.True(t, published)
	conflict := model.Channel{Type: constant.ChannelTypeOpenAI, Name: "conflict", Key: "unused", Status: 1, Models: "voice-pro", Group: "default"}
	require.NoError(t, conflict.Insert())
	model.InitChannelCache()
	snap, err := model.GetModelPricingSnapshot([]string{"voice-pro"})
	require.NoError(t, err)
	require.Len(t, snap.Entries, 1)
	assert.True(t, snap.Entries[0].AudioPricingConflict)
	assert.Equal(t, seedPrice, snap.Entries[0].Configured["billing_setting.billing_expr"])
	assert.ErrorContains(t, model.ValidateModelPricing("voice-pro", model.PricingValues{"billing_setting.billing_expr": seedPrice}), "conflict")
}

const (
	seedSpeech = `{"model":"voice-pro","input":"hello"}`
	seedNative = `{"model":"voice-pro","content":[{"type":"text","text":"hello"}]}`
	seedSplit  = `{"model":"voice-pro","content":[{"type":"text","text":"split"},{"type":"audio_url","role":"separate_audio","audio_url":{"url":"https://media.test/a.wav"}}]}`
	seedDub    = `{"model":"voice-pro","content":[{"type":"video_url","role":"dubbing_video","video_url":{"url":"tos://bucket/in.mp4"}}],"include":["video_url","subtitles.srt","subtitles_source.srt"],"dubbing_config":{"target_language":"en","dialogue_enhancement":"medium","glossaries":[{"source":"ark"}]}}`
	seedTrack  = `{"url":"https://media.test/out.wav","type":"speaker","description":"voice"}`
)

func TestSeedAudioMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, path, input, kind, format string
		reserve, ms, charge             int
	}{
		{"voice", speechEndpoint, `{"input":"hello","model":"voice-pro","voice":"zh_female_test","audio_urls":["file://file-test","speaker://abc","https://media.test/one.mp3"],"speech_rate":0,"pitch_rate":0,"loudness_rate":0,"watermark":false,"sample_rate":48000,"response_format":"ogg_opus"}`, "generation", "audio/ogg", 3600000, 1, 10},
		{"image", speechEndpoint, `{"input":"hello","model":"voice-pro","image_url":"https://media.test/face.jpg","response_format":"mp3"}`, "generation", "audio/mpeg", 3600000, 25080, 250800},
		{"video", speechEndpoint, `{"input":"hello","model":"voice-pro","voice":"speaker://abc","video_url":"https://media.test/film.mp4","response_format":"pcm","seconds":0,"audio_type":"generation"}`, "video_reference", "audio/pcm", 21600000, 90000, 5400000},
		{"dubbing", seedEndpoint, seedDub, "dubbing", "application/json", 14400000, 60000, 2400000},
		{"separation", seedEndpoint, seedSplit, "separation", "application/json", 7560000, 180000, 630000},
		{"max separation", seedEndpoint, seedSplit, "separation", "application/json", 7560000, 2160000, 7560000},
		{"max generation", seedEndpoint, seedNative, "generation", "application/json", 3600000, 360000, 3600000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracks := seedTrack
			if tc.kind == "separation" {
				tracks += `,{"url":"https://media.test/2","type":"sfx","description":"FX"},{"url":"https://media.test/3","type":"bgm","description":"music"}`
			}
			extra := ""
			if tc.kind == "dubbing" {
				extra = `,"video_url":"https://media.test/out.mp4","subtitles":[{"url":"https://media.test/en"}],"subtitles_source":[{"url":"https://media.test/zh"}]`
			}
			reply := fmt.Sprintf(`{"content":{"audios":[%s]%s},"usage":{"duration_ms":%d,"final_duration_ms":9}}`, tracks, extra, tc.ms)
			calls := make(chan string, 3)
			h := newSeedGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					assert.Equal(t, "/out.wav", r.URL.Path)
					calls <- "GET"
					w.Header().Set("Content-Type", tc.format)
					io.WriteString(w, "audio")
					return
				}
				assert.Equal(t, seedEndpoint, r.URL.Path)
				data, _ := io.ReadAll(r.Body)
				calls <- string(data)
				var u model.User
				var token model.Token
				assert.NoError(t, model.DB.First(&u).Error)
				assert.NoError(t, model.DB.First(&token).Error)
				assert.Equal(t, 100000000-tc.reserve, u.Quota)
				assert.Equal(t, u.Quota, token.RemainQuota)
				answer := reply
				if tc.path == speechEndpoint {
					answer = strings.ReplaceAll(answer, "https://media.test", "http://"+r.Host)
				}
				io.WriteString(w, answer)
			}))
			operation_setting.GetQuotaSetting().TrustQuotaUSD = 1
			require.NoError(t, model.DB.Model(&h.token).Updates(map[string]any{"model_limits_enabled": true, "model_limits": "voice-pro"}).Error)
			require.NoError(t, model.DB.Model(&h.ark).Update("base_url", *h.ark.BaseURL+"/api/v3/").Error)
			model.InitChannelCache()
			status, mime, body := h.post(t, tc.path, tc.input, seedToken)
			require.Equal(t, 200, status, body)
			assert.Contains(t, mime, tc.format)
			require.NotEmpty(t, calls)
			got := <-calls
			assert.Equal(t, seedModel, gjson.Get(got, "model").String())
			if tc.path == seedEndpoint {
				assert.JSONEq(t, reply, body)
				assert.JSONEq(t, strings.Replace(tc.input, "voice-pro", seedModel, 1), got)
			} else {
				require.Len(t, calls, 1)
				assert.Equal(t, "GET", <-calls)
				assert.Equal(t, "audio", body)
				assert.Equal(t, gjson.Get(tc.input, "response_format").String(), gjson.Get(got, "output_format").String())
			}
			assert.Empty(t, calls)
			switch tc.name {
			case "voice":
				assert.JSONEq(t, `{"speech_rate":0,"pitch_rate":0,"loudness_rate":0,"sample_rate":48000}`, gjson.Get(got, "audio_config").Raw)
				assert.Equal(t, "false", gjson.Get(got, "watermark").Raw)
				assert.JSONEq(t, `["speaker://zh_female_test","file://file-test","speaker://abc","https://media.test/one.mp3"]`, gjson.Get(got, "content.#.audio_url.url").Raw)
			case "image":
				assert.Equal(t, "reference_image", gjson.Get(got, "content.1.role").String())
			case "video":
				assert.Equal(t, "reference_video", gjson.Get(got, "content.2.role").String())
				assert.Equal(t, "speaker://abc", gjson.Get(got, "content.1.audio_url.url").String())
				assert.False(t, gjson.Get(got, "seconds").Exists())
				assert.False(t, gjson.Get(got, "audio_type").Exists())
			}
			after := h.balance(t, h.ark)
			assert.Equal(t, seedBalance{100000000 - tc.charge, 100000000 - tc.charge, tc.charge, tc.charge, 1}, after)
			var log model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).First(&log).Error)
			assert.Equal(t, tc.kind, gjson.Get(log.Other, "usage_facts.audio_type").String())
			assert.Equal(t, tc.kind, gjson.Get(log.Other, "matched_tier").String())
			assert.EqualValues(t, tc.ms, gjson.Get(log.Other, "duration_ms").Int())
			assert.Equal(t, base64.StdEncoding.EncodeToString([]byte(seedPrice)), gjson.Get(log.Other, "expr_b64").String())
			assert.EqualValues(t, 600000, gjson.Get(log.Other, "quota_per_unit").Int())
			assert.Equal(t, tc.charge, log.Quota)
			assert.Equal(t, float64(tc.ms)/1000, gjson.Get(log.Other, "usage_facts.seconds").Float())
		})
	}
}

func TestSeedAudioBoundaries(t *testing.T) {
	var posts, gets atomic.Int32
	answers := make(chan string, 1)
	h := newSeedGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			gets.Add(1)
			http.NotFound(w, r)
			return
		}
		posts.Add(1)
		select {
		case reply := <-answers:
			io.WriteString(w, reply)
		default:
			http.Error(w, "unexpected retry", 500)
		}
	}))
	common.RetryTimes = 1
	require.NoError(t, model.DB.Model(&h.ark).Update("status_code_mapping", `{"502":"503"}`).Error)
	model.InitChannelCache()
	before := h.balance(t, h.ark)
	for _, tc := range []struct {
		name, body, reply string
		status            int
	}{
		{"missing", seedNative, `{"content":{"audios":[` + seedTrack + `]}}`, 502},
		{"empty", seedNative, `{"content":{"audios":[]},"usage":{"duration_ms":1000}}`, 502},
		{"multiple", seedSpeech, `{"content":{"audios":[` + seedTrack + "," + seedTrack + `]},"usage":{"duration_ms":1000}}`, 502},
		{"zero", seedSpeech, "0", 502}, {"negative", seedNative, "-1", 502}, {"fraction", seedNative, "1.25", 502},
		{"overflow", seedNative, "18446744073709551617", 502}, {"over", seedNative, "360001", 502}, {"over separation", seedSplit, "2160001", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := tc.reply
			if reply[0] != '{' {
				reply = `{"content":{"audios":[` + seedTrack + `]},"usage":{"duration_ms":` + reply + `}}`
			}
			path := seedEndpoint
			if tc.body == seedSpeech {
				path = speechEndpoint
			}
			answers <- reply
			posts.Store(0)
			status, _, _ := h.post(t, path, tc.body, seedToken)
			assert.Equal(t, tc.status, status)
			assert.Equal(t, int32(1), posts.Load())
			assert.Zero(t, gets.Load())
			assert.Equal(t, before, h.balance(t, h.ark))
			var anomaly model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeError).Last(&anomaly).Error)
			assert.Equal(t, 502, int(gjson.Get(anomaly.Other, "status_code").Int()))
			assert.NotContains(t, anomaly.Other, "media.test")
		})
	}
}

func TestSeedAudioRejectBeforeSubmit(t *testing.T) {
	var posts atomic.Int32
	h := newSeedGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { posts.Add(1); http.Error(w, "unexpected", 500) }))
	before := h.balance(t, h.ark)
	for _, entry := range []struct{ path, body string }{{seedEndpoint, seedNative}, {speechEndpoint, seedSpeech}} {
		status, _, _ := h.post(t, entry.path, entry.body, "")
		assert.Equal(t, 401, status)
		require.NoError(t, model.DB.Model(&h.token).Updates(map[string]any{"model_limits_enabled": true, "model_limits": "gpt-4o-mini"}).Error)
		status, _, _ = h.post(t, entry.path, entry.body, seedToken)
		assert.Equal(t, 403, status)
		require.NoError(t, model.DB.Model(&h.token).Update("model_limits_enabled", false).Error)
	}
	status, _, _ := h.post(t, speechEndpoint, `{"input":"hello"}`, seedToken)
	assert.Equal(t, 400, status)
	for _, param := range []string{`"voice":"alloy"`, `"speed":1.1`, `"stream":true`, `"stream_format":"sse"`, `"response_format":"flac"`, `"response_format":"ogg_opus","sample_rate":24000`, `"speech_rate":101`, `"pitch_rate":13`, `"image_url":"https://media.test/image","voice":"speaker://voice"`, `"content":[{"role":"separate_audio"}]`, `"dubbing_config":{}`, `"role":"dubbing_video"`, `"separate_audio":true`, `"video_url":["a","b"]`, `"voice":"a","audio_urls":["file://a","file://b","file://c","file://d","file://e","file://f"]`} {
		status, _, _ := h.post(t, speechEndpoint, strings.TrimSuffix(seedSpeech, "}")+","+param+"}", seedToken)
		assert.Equal(t, 400, status, param)
	}
	for _, body := range []string{`{"content":[]}`, `{"model":"voice-pro"}`, strings.Replace(seedDub, "dubbing_video", "reference_video", 1), strings.Replace(seedSplit, "https://media.test/a.wav", "speaker://id", 1), strings.Replace(seedNative, "hello", "", 1)} {
		status, _, _ := h.post(t, seedEndpoint, body, seedToken)
		assert.Equal(t, 400, status, body)
	}
	original := *h.ark.ModelMapping
	for _, mapping := range []string{`{"voice-pro":"ep-test"}`, `{"voice-pro":"b","b":"voice-pro"}`} {
		require.NoError(t, model.DB.Model(&h.ark).Update("model_mapping", mapping).Error)
		model.InitChannelCache()
		status, _, _ := h.post(t, seedEndpoint, seedNative, seedToken)
		assert.Equal(t, 400, status)
	}
	require.NoError(t, model.DB.Model(&h.ark).Updates(map[string]any{"model_mapping": original, "param_override": `{"content":[{"type":"text","text":"changed"}]}`}).Error)
	model.InitChannelCache()
	status, _, result := h.post(t, seedEndpoint, seedSplit, seedToken)
	assert.Equal(t, 400, status)
	assert.Contains(t, result, "changed billing tier")
	assert.Zero(t, posts.Load())
	assert.Equal(t, before, h.balance(t, h.ark))
}

func TestSeedAudioRateLimit(t *testing.T) {
	var posts atomic.Int32
	h := newSeedGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { posts.Add(1) }))
	enabled, total, minutes, success := setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitDurationMinutes, setting.ModelRequestRateLimitSuccessCount
	t.Cleanup(func() {
		setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitDurationMinutes, setting.ModelRequestRateLimitSuccessCount = enabled, total, minutes, success
	})
	setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitDurationMinutes, setting.ModelRequestRateLimitSuccessCount = true, 1, 1, 0
	before := h.balance(t, h.ark)
	h.post(t, speechEndpoint, `{"model":"voice-pro"}`, seedToken)
	status, _, _ := h.post(t, seedEndpoint, seedNative, seedToken)
	assert.Equal(t, 429, status)
	assert.Zero(t, posts.Load())
	assert.Equal(t, before, h.balance(t, h.ark))
}

func TestSeedAudioDelivery(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		retries, posts, gets, status, charge int
	}{
		{"download failure", 0, 1, 1, 502, 0}, {"download retry", 1, 2, 2, 200, 250800},
		{"all downloads fail", 1, 2, 2, 502, 0}, {"mixed mapping", 1, 1, 1, 400, 0},
		{"retry reprice", 1, 2, 1, 200, 501600}, {"retry insufficient", 1, 1, 0, 403, 0},
		{"upstream failure", 1, 2, 1, 200, 250800}, {"malformed JSON", 0, 1, 0, 502, 0},
		{"oversized file", 0, 1, 1, 502, 0}, {"empty file", 0, 1, 1, 502, 0},
		{"wrong content type", 0, 1, 1, 502, 0}, {"timeout", 0, 1, 1, 502, 0},
		{"client write failure", 1, 1, 1, 200, 250800},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts, gets atomic.Int32
			server := func(second bool) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == "GET" {
						gets.Add(1)
						assert.Empty(t, r.Header.Get("Authorization"))
						if tc.name == "timeout" {
							<-r.Context().Done()
							return
						}
						if tc.name == "oversized file" || tc.name == "empty file" {
							w.Header().Set("Content-Type", "audio/wav")
							if tc.name == "oversized file" {
								w.Header().Set("Content-Length", "67108865")
							}
							return
						}
						if tc.name == "wrong content type" {
							w.Header().Set("Content-Type", "text/html")
							io.WriteString(w, "expired")
							return
						}
						if tc.name == "all downloads fail" || !second && tc.name != "client write failure" {
							http.NotFound(w, r)
							return
						}
						w.Header().Set("Content-Type", "audio/wav")
						io.WriteString(w, "test-audio")
						return
					}
					count := posts.Add(1)
					assert.Equal(t, second, count == 2)
					assert.Equal(t, seedEndpoint, r.URL.Path)
					data, _ := io.ReadAll(r.Body)
					assert.Equal(t, seedModel, gjson.GetBytes(data, "model").String())
					assert.Equal(t, "hello", gjson.GetBytes(data, "content.0.text").String())
					assert.Equal(t, !second, gjson.GetBytes(data, "watermark").Exists())
					key := "ark-test"
					if second {
						key = "backup-test"
					}
					assert.True(t, r.Header.Get("Authorization") == "Bearer "+key)
					var token model.Token
					assert.NoError(t, model.DB.First(&token).Error)
					reprice := tc.name == "retry reprice" || tc.name == "retry insufficient"
					held := 3600000
					if reprice && second {
						held = 7200000
					}
					assert.Equal(t, 100000000-held, token.RemainQuota)
					if reprice && !second {
						assert.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"billing_setting.billing_expr": `{"voice-pro":"tier(\"new\", u(\"seconds\") * 2 / 60)"}`}))
					}
					if (tc.name == "upstream failure" || reprice) && !second {
						http.Error(w, "busy at https://media.test/file?signature=secret", 503)
						return
					}
					if tc.name == "malformed JSON" {
						io.WriteString(w, "{")
						return
					}
					fmt.Fprintf(w, `{"content":{"audios":[{"url":"http://%s/download?signature=secret"}]},"usage":{"duration_ms":25080}}`, r.Host)
				})
			}
			h := newSeedGateway(t, server(false))
			h.failDelivery.Store(tc.name == "client write failure")
			if tc.name == "retry insufficient" {
				require.NoError(t, model.DB.Model(&h.user).Update("quota", 4000000).Error)
			}
			if tc.name == "timeout" {
				client := service.GetSSRFProtectedHTTPClient()
				old := client.Timeout
				client.Timeout = 200 * time.Millisecond
				t.Cleanup(func() { client.Timeout = old })
			}
			common.RetryTimes = tc.retries
			require.NoError(t, model.DB.Model(&h.ark).Updates(map[string]any{"priority": 10, "param_override": `{"watermark":true}`}).Error)
			backup := httptest.NewServer(server(true))
			t.Cleanup(backup.Close)
			fetch := system_setting.GetFetchSetting()
			fetch.AllowedPorts = append(fetch.AllowedPorts, strings.Split(backup.URL, ":")[2])
			mapping := `{"voice-pro":"` + seedModel + `"}`
			if tc.name == "mixed mapping" {
				mapping = `{"voice-pro":"tts-1"}`
			}
			base := backup.URL + seedEndpoint
			b := model.Channel{Type: constant.ChannelTypeVolcEngine, Name: "backup", Key: "backup-test", BaseURL: &base, Status: 1, Models: h.ark.Models, Group: "default", ModelMapping: &mapping}
			require.NoError(t, b.Insert())
			model.InitChannelCache()
			status, _, body := h.post(t, speechEndpoint, seedSpeech, seedToken)
			assert.Equal(t, tc.status, status, body)
			assert.EqualValues(t, tc.posts, posts.Load())
			assert.EqualValues(t, tc.gets, gets.Load())
			assert.NotContains(t, body, "signature")
			a := h.balance(t, h.ark)
			next := h.balance(t, b)
			assert.Equal(t, 100000000-tc.charge, a.token)
			assert.Equal(t, h.user.Quota-tc.charge, a.wallet)
			assert.Equal(t, tc.charge, a.used)
			assert.Equal(t, tc.charge, a.channel+next.channel)
			if tc.charge == 0 {
				assert.Zero(t, a.logs)
				return
			}
			require.Equal(t, 1, a.logs)
			var log model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).First(&log).Error)
			if tc.name == "client write failure" {
				assert.True(t, gjson.Get(log.Other, "admin_info.delivery_failed").Bool())
				assert.Empty(t, body)
			} else {
				assert.Equal(t, b.Id, log.ChannelId)
				assert.Equal(t, "test-audio", body)
			}
		})
	}
}

func TestSeedAudioFunding(t *testing.T) {
	for _, tc := range []string{"wallet", "limited token", "subscription", "zero price", "missing price", "ordinary speech", "legacy ratio", "saturation", "frozen price"} {
		t.Run(tc, func(t *testing.T) {
			var posts atomic.Int32
			h := newSeedGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := posts.Add(1)
				if tc == "subscription" {
					var sub model.UserSubscription
					assert.NoError(t, model.DB.First(&sub).Error)
					assert.EqualValues(t, 3600000, sub.AmountUsed)
				}
				if tc == "frozen price" && call == 1 {
					assert.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"billing_setting.billing_expr": `{"voice-pro":"tier(\"base\", u(\"seconds\") * 2 / 60)"}`}))
				}
				io.WriteString(w, `{"content":{"audios":[`+seedTrack+`]},"usage":{"duration_ms":90000}}`)
			}))
			charge := 0
			status := 403
			switch tc {
			case "wallet":
				require.NoError(t, model.DB.Model(&h.user).Update("quota", 3599999).Error)
			case "limited token":
				require.NoError(t, model.DB.Model(&h.token).Update("remain_quota", 3599999).Error)
			case "subscription":
				plan := model.SubscriptionPlan{Title: "audio", DurationUnit: model.SubscriptionDurationDay, DurationValue: 1, QuotaResetPeriod: model.SubscriptionResetNever, TotalAmount: 4000000, Enabled: true}
				require.NoError(t, model.DB.Create(&plan).Error)
				now := model.GetDBTimestamp()
				sub := model.UserSubscription{UserId: h.user.Id, PlanId: plan.Id, AmountTotal: 4000000, StartTime: now, EndTime: now + 3600, Status: "active"}
				require.NoError(t, model.DB.Create(&sub).Error)
				require.NoError(t, model.DB.Model(&h.user).Update("setting", `{"billing_preference":"subscription_only"}`).Error)
				t.Cleanup(func() { _ = model.PurgeSubscriptionPlanCache() })
				status, charge = 200, 900000
			case "frozen price":
				original := ratio_setting.GroupRatio2JSONString()
				require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1.5}`))
				t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(original)) })
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"billing_setting.billing_expr": `{"voice-pro":"tier(\"base\", 0.1 + u(\"seconds\") * 1 / 60)"}`}))
				status, charge = 200, 1440000
			case "zero price":
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"billing_setting.billing_expr": `{"voice-pro":"tier(\"base\", u(\"seconds\") * 0 / 60)"}`}))
				status = 200
			case "missing price":
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"billing_setting.billing_expr": `{"` + seedModel + `":"tier(\"base\", u(\"seconds\") * 1 / 60)"}`}))
				status = 400
			case "ordinary speech":
				require.NoError(t, model.DB.Model(&h.ark).Update("model_mapping", `{"voice-pro":"ep-test"}`).Error)
				model.InitChannelCache()
				status = 400
			case "legacy ratio":
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"billing_setting.billing_mode": `{"voice-pro":"ratio"}`}))
				status = 400
			case "saturation":
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"billing_setting.billing_expr": `{"voice-pro":"tier(\"base\", u(\"seconds\") * 1000000000)"}`}))
				status = 400
			}
			before := h.balance(t, h.ark)
			path, input := seedEndpoint, seedNative
			if tc == "ordinary speech" {
				path, input = speechEndpoint, seedSpeech
			}
			actual, _, body := h.post(t, path, input, seedToken)
			require.Equal(t, status, actual, body)
			after := h.balance(t, h.ark)
			if tc == "saturation" {
				var anomaly model.Log
				require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeError).Last(&anomaly).Error)
				assert.True(t, gjson.Get(anomaly.Other, "admin_info.quota_saturation").Exists(), anomaly.Other)
			}
			if status != 200 {
				assert.Zero(t, posts.Load())
				assert.Equal(t, before, after)
				return
			}
			assert.EqualValues(t, 1, posts.Load())
			assert.Equal(t, charge, before.token-after.token)
			assert.Equal(t, charge, after.used)
			assert.Equal(t, charge, after.channel)
			assert.Equal(t, 1, after.logs)
			if tc == "subscription" {
				var sub model.UserSubscription
				require.NoError(t, model.DB.First(&sub).Error)
				assert.EqualValues(t, charge, sub.AmountUsed)
				assert.Equal(t, before.wallet, after.wallet)
			} else {
				assert.Equal(t, charge, before.wallet-after.wallet)
			}
			if tc == "frozen price" {
				status, _, _ := h.post(t, seedEndpoint, seedNative, seedToken)
				require.Equal(t, 200, status)
				assert.Equal(t, 2700000, after.wallet-h.balance(t, h.ark).wallet)
			}
		})
	}
}

func TestSeedAudioLegacyRoutes(t *testing.T) {
	for _, path := range []string{speechEndpoint, "/v1/audio/transcriptions", "/v1/audio/translations"} {
		t.Run(path, func(t *testing.T) {
			var calls atomic.Int32
			h := newSeedGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assert.Equal(t, path, r.URL.Path)
				w.Header().Set("Content-Type", gin.MIMEJSON)
				if path == speechEndpoint {
					assert.True(t, r.Header.Get("Authorization") == "Bearer;legacy-test")
					data, _ := io.ReadAll(r.Body)
					assert.Equal(t, "hello", gjson.GetBytes(data, "request.text").String())
					assert.Equal(t, 1.25, gjson.GetBytes(data, "audio.speed_ratio").Float())
					assert.Equal(t, "zh_male_M392_conversation_wvae_bigtts", gjson.GetBytes(data, "audio.voice_type").String())
					io.WriteString(w, `{"code":3000,"data":"YXVkaW8="}`)
					return
				}
				assert.True(t, r.Header.Get("Authorization") == "Bearer speech-test")
				assert.Equal(t, "whisper-1", r.FormValue("model"))
				file, _, err := r.FormFile("file")
				if assert.NoError(t, err) {
					defer file.Close()
					data, _ := io.ReadAll(file)
					assert.Equal(t, "audio", string(data))
				}
				io.WriteString(w, `{"text":"hello","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
			}))
			ch := h.speech
			body := "audio"
			want := 60
			if path == speechEndpoint {
				require.NoError(t, model.DB.Model(&ch).Updates(map[string]any{"type": constant.ChannelTypeVolcEngine, "key": "app|legacy-test", "model_mapping": `{"tts-1":"ep-test"}`}).Error)
				body = `{"model":"tts-1","voice":"alloy","speed":1.25,"input":"hello","response_format":"wav","video_url":["ignored"],"metadata":{"request":{"operation":"query"}}}`
				want = 15
			} else {
				constant.CountToken = false
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
					"billing_setting.billing_mode": `{"whisper-1":"tiered_expr"}`,
					"billing_setting.billing_expr": `{"whisper-1":"tier(\"speech\", p * 5 + c * 10)"}`,
				}))
				ch = model.Channel{Type: constant.ChannelTypeOpenAI, Name: "whisper", Models: "whisper-1", Group: "default", Key: h.speech.Key, Status: 1, BaseURL: h.speech.BaseURL}
				require.NoError(t, ch.Insert())
			}
			model.InitChannelCache()
			before := h.balance(t, ch)
			status, mime, result := h.post(t, path, body, seedToken)
			require.Equal(t, 200, status, result)
			if path == speechEndpoint {
				assert.Equal(t, "audio/wav", mime)
				assert.Equal(t, "audio", result)
			} else {
				assert.Equal(t, "hello", gjson.Get(result, "text").String())
			}
			assert.EqualValues(t, 1, calls.Load())
			assert.Equal(t, seedBalance{before.wallet - want, before.token - want, want, want, 1}, h.balance(t, ch))
		})
	}
}
