package volcengine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

func (a *Adaptor) ConvertSeedSpeech(c *gin.Context, r *dto.SeedSpeechRequest) (*dto.SeedAudioRequest, error) {
	if r.Speed != nil || r.StreamFormat != "" || lo.FromPtr(r.Stream) || r.Instructions != "" {
		return nil, errors.New(i18n.T(c, i18n.MsgSeedAudioSpeech))
	}
	if r.Content != nil || r.DubbingConfig != nil || r.Include != nil || r.TaskType != nil || r.Metadata != nil ||
		r.Role != nil || r.SeparateAudio != nil || r.DubbingVideo != nil {
		return nil, errors.New(i18n.T(c, i18n.MsgSeedAudioNative))
	}
	req := &dto.SeedAudioRequest{Model: r.Model, OutputFormat: r.ResponseFormat, Watermark: r.Watermark,
		Content: []dto.SeedAudioContent{{Type: "text", Text: r.Input}}}
	if r.SeedAudioConfig != (dto.SeedAudioConfig{}) {
		req.AudioConfig = &r.SeedAudioConfig
	}
	if r.Voice != "" {
		voice := r.Voice
		if !strings.Contains(voice, ":") {
			switch strings.ToLower(voice) {
			case "alloy", "ash", "ballad", "coral", "echo", "fable", "onyx", "nova", "sage", "shimmer", "verse", "marin", "cedar":
				return nil, errors.New(i18n.T(c, i18n.MsgSeedAudioVoice))
			}
			voice = "speaker://" + voice
		}
		req.Content = append(req.Content, dto.SeedAudioContent{Type: "audio_url", Role: "reference_audio", AudioURL: &dto.SeedMediaURL{URL: voice}})
	}
	for _, ref := range r.AudioURLs {
		req.Content = append(req.Content, dto.SeedAudioContent{Type: "audio_url", Role: "reference_audio", AudioURL: &dto.SeedMediaURL{URL: ref}})
	}
	if r.ImageURL != "" {
		req.Content = append(req.Content, dto.SeedAudioContent{Type: "image_url", Role: "reference_image", ImageURL: &dto.SeedMediaURL{URL: r.ImageURL}})
	}
	if r.VideoURL != "" {
		req.Content = append(req.Content, dto.SeedAudioContent{Type: "video_url", Role: "reference_video", VideoURL: &dto.SeedMediaURL{URL: r.VideoURL}})
	}
	return req, nil
}

func validSeedMedia(raw, role string) bool {
	if strings.HasPrefix(raw, "data:") {
		prefix, data, ok := strings.Cut(raw, ";base64,")
		if !ok || data == "" {
			return false
		}
		switch role {
		case "reference_audio", "separate_audio":
			return prefix == "data:audio/wav" || prefix == "data:audio/mp3"
		case "reference_image":
			return strings.HasPrefix(prefix, "data:image/")
		}
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https", "http":
		return true
	case "speaker", "file":
		return role == "reference_audio" && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
	case "tos":
		return role == "reference_video" || role == "dubbing_video" || role == "subtitle"
	}
	return false
}

// SeedAudioType validates the exact request submitted to Ark. Client-provided
// usage and metadata never select the billing tier.
func SeedAudioType(c *gin.Context, req *dto.SeedAudioRequest) (string, error) {
	invalid := errors.New(i18n.T(c, i18n.MsgSeedAudioContent))
	if lo.FromPtr(req.Stream) || len(req.Content) == 0 || len(req.Content) > 8 {
		return "", invalid
	}
	var text, audio, image, video int
	var separation, dubbing bool
	for _, part := range req.Content {
		switch part.Type {
		case "text":
			if strings.TrimSpace(part.Text) == "" || part.Role != "" || part.AudioURL != nil || part.ImageURL != nil || part.VideoURL != nil {
				return "", invalid
			}
			text++
		case "audio_url":
			if part.Text != "" || part.ImageURL != nil || part.VideoURL != nil || part.AudioURL == nil || (part.Role != "reference_audio" && part.Role != "separate_audio") || !validSeedMedia(part.AudioURL.URL, part.Role) {
				return "", invalid
			}
			audio++
			separation = separation || part.Role == "separate_audio"
		case "image_url":
			if part.Text != "" || part.AudioURL != nil || part.VideoURL != nil || part.ImageURL == nil || part.Role != "reference_image" || !validSeedMedia(part.ImageURL.URL, part.Role) {
				return "", invalid
			}
			image++
		case "video_url":
			if part.Text != "" || part.AudioURL != nil || part.ImageURL != nil || part.VideoURL == nil || (part.Role != "reference_video" && part.Role != "dubbing_video") || !validSeedMedia(part.VideoURL.URL, part.Role) {
				return "", invalid
			}
			video++
			dubbing = dubbing || part.Role == "dubbing_video"
		default:
			return "", invalid
		}
	}
	if image > 1 || video > 1 || audio > 6 || image > 0 && audio+video > 0 || dubbing != (req.DubbingConfig != nil) {
		return "", invalid
	}
	kind := billing_setting.SeedGeneration
	switch {
	case dubbing:
		cfg := req.DubbingConfig
		if len(req.Content) != 1 || strings.TrimSpace(cfg.TargetLanguage) == "" || len(cfg.Glossaries) > 20 {
			return "", invalid
		}
		if sub := cfg.CustomSubtitle; sub != nil && (sub.Format != "srt" || !validSeedMedia(sub.URL, "subtitle") || len(cfg.Glossaries) > 0) {
			return "", invalid
		}
		for _, g := range cfg.Glossaries {
			if strings.TrimSpace(g.Source) == "" {
				return "", invalid
			}
		}
		kind = billing_setting.SeedDubbing
	case text != 1:
		return "", invalid
	case separation:
		if len(req.Content) != 2 {
			return "", invalid
		}
		kind = billing_setting.SeedSeparation
	case video == 1:
		kind = billing_setting.SeedVideoReference
	}
	for _, item := range req.Include {
		switch item {
		case "video_url":
			if video != 1 {
				return "", invalid
			}
		case "subtitles.srt", "subtitles.jsonl":
			if separation {
				return "", invalid
			}
		case "subtitles_source.srt", "subtitles_source.jsonl":
			if !dubbing {
				return "", invalid
			}
		default:
			return "", invalid
		}
	}
	if req.OutputFormat != "" && getContentTypeByEncoding(req.OutputFormat) == "application/octet-stream" {
		return "", errors.New(i18n.T(c, i18n.MsgSeedAudioFormat))
	}
	if cfg := req.AudioConfig; cfg != nil {
		if rate := cfg.SampleRate; rate != nil && (!slices.Contains([]int{8000, 16000, 24000, 32000, 44100, 48000}, *rate) || req.OutputFormat == "ogg_opus" && *rate != 48000) {
			return "", errors.New(i18n.T(c, i18n.MsgSeedAudioSampleRate))
		}
		if (separation || dubbing) && (cfg.SpeechRate != nil || cfg.LoudnessRate != nil || cfg.PitchRate != nil) {
			return "", invalid
		}
		speech, loudness, pitch := lo.FromPtr(cfg.SpeechRate), lo.FromPtr(cfg.LoudnessRate), lo.FromPtr(cfg.PitchRate)
		if speech < -50 || speech > 100 || loudness < -50 || loudness > 100 || pitch < -12 || pitch > 12 {
			return "", errors.New(i18n.T(c, i18n.MsgSeedAudioConfig))
		}
	}
	return kind, nil
}

type SeedAudioUsage struct {
	DurationMS     int64
	DeliveryFailed bool
}

func seedAudioResponse(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (any, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)
	var result struct {
		Error        *struct{} `json:"error"`
		OutputFormat string    `json:"output_format"`
		Content      struct {
			Audios []dto.SeedMediaURL `json:"audios"`
		} `json:"content"`
		Usage struct {
			Duration json.RawMessage `json:"duration_ms"`
		} `json:"usage"`
	}
	const maxJSON = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSON+1))
	if err != nil || len(data) > maxJSON || common.Unmarshal(data, &result) != nil || result.Error != nil {
		return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioResponse)), types.ErrorCodeBadResponse, 502)
	}
	tracks := 1
	kind, _ := info.TieredBillingSnapshot.UsageFacts["audio_type"].(string)
	if kind == billing_setting.SeedSeparation {
		tracks = billing_setting.SeedMaxTracks
	}
	if len(result.Content.Audios) == 0 || len(result.Content.Audios) > tracks {
		return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioTracks)), types.ErrorCodeBadResponse, 502, types.ErrOptionWithSkipRetry())
	}
	for _, audio := range result.Content.Audios {
		if !validSeedMedia(audio.URL, "output") {
			return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioTrackURL)), types.ErrorCodeBadResponse, 502, types.ErrOptionWithSkipRetry())
		}
	}
	duration, err := strconv.ParseInt(string(result.Usage.Duration), 10, 64)
	if err != nil || duration <= 0 || duration > int64(billing_setting.SeedAudioMaxSeconds(kind))*1000 {
		return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioDuration)), types.ErrorCodeBadResponse, 502, types.ErrOptionWithSkipRetry())
	}
	contentType := gin.MIMEJSON
	if info.RelayFormat == types.RelayFormatOpenAIAudio {
		contentType = getContentTypeByEncoding(cmp.Or(result.OutputFormat, info.OutputAudioFormat, "wav"))
		if contentType == "application/octet-stream" {
			return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioResponse)), types.ErrorCodeBadResponse, 502, types.ErrOptionWithSkipRetry())
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
		defer cancel()
		file, err := service.DoDownloadRequestWithContext(ctx, result.Content.Audios[0].URL)
		if err != nil {
			return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioDownload)), types.ErrorCodeBadResponse, 502)
		}
		defer file.Body.Close()
		// A six-minute mono PCM at 48 kHz, 16-bit needs about 35 MB.
		const maxAudio = 64 << 20
		media, _, _ := mime.ParseMediaType(file.Header.Get("Content-Type"))
		switch media {
		case "audio/x-wav":
			media = "audio/wav"
		case "audio/mp3":
			media = "audio/mpeg"
		case "application/ogg":
			media = "audio/ogg"
		}
		if file.StatusCode != http.StatusOK || file.ContentLength > maxAudio || (media != contentType && media != "application/octet-stream") {
			return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioDownload)), types.ErrorCodeBadResponse, 502)
		}
		data, err = io.ReadAll(io.LimitReader(file.Body, maxAudio+1))
		if err != nil || len(data) == 0 || len(data) > maxAudio {
			return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioFile)), types.ErrorCodeBadResponse, 502)
		}
	}
	usage := SeedAudioUsage{DurationMS: duration}
	c.Header("Content-Type", contentType)
	c.Status(http.StatusOK)
	if n, err := c.Writer.Write(data); err != nil || n != len(data) {
		usage.DeliveryFailed = true
		logger.LogError(c, common.LogText("Seed Audio client delivery failed after generation"))
	}
	return usage, nil
}
