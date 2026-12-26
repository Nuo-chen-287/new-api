package relay

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relay/channel/volcengine"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"

	"github.com/gin-gonic/gin"
)

func AudioHelper(c *gin.Context, info *relaycommon.RelayInfo) (newAPIError *types.NewAPIError) {
	info.InitChannelMeta(c)

	var request dto.Request
	var err error
	switch original := info.Request.(type) {
	case *dto.AudioRequest:
		request, err = common.DeepCopy(original)
	case *dto.SeedAudioRequest:
		request, err = common.DeepCopy(original)
	default:
		err = errors.New("invalid audio request type")
	}
	if err != nil {
		return types.NewError(err, types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}
	if err = helper.ModelMappedHelper(c, info, request); err != nil {
		return types.NewErrorWithStatusCode(err, types.ErrorCodeChannelModelMappedError, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	native := info.RelayMode == relayconstant.RelayModeSeedAudio
	seed := (native || info.RelayMode == relayconstant.RelayModeAudioSpeech) && info.UpstreamModelName == billing_setting.SeedAudioModel
	incompatible := native && !seed || seed && info.ChannelType != constant.ChannelTypeVolcEngine
	if incompatible || info.RetryIndex > 0 && seed != info.SeedAudio {
		return types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioChannel)), types.ErrorCodeInvalidRequest, 400, types.ErrOptionWithSkipRetry())
	}
	info.SeedAudio = seed
	adaptor := GetAdaptor(info.ApiType)
	if adaptor == nil {
		return types.NewError(fmt.Errorf("invalid api type: %d", info.ApiType), types.ErrorCodeInvalidApiType, types.ErrOptionWithSkipRetry())
	}
	adaptor.Init(info)

	var ioReader io.Reader
	if seed {
		ioReader, newAPIError = seedAudioRequest(c, info, adaptor.(*volcengine.Adaptor), request)
		if newAPIError != nil {
			return newAPIError
		}
	} else {
		if info.RelayMode == relayconstant.RelayModeAudioSpeech {
			if info.Billing == nil && !info.PriceData.FreeModel {
				if err := PrepareRequestBilling(c, info); err != nil {
					// Before deferral a pricing failure ended the request before any retry.
					return types.NewError(err, err.GetErrorCode(), types.ErrOptionWithSkipRetry())
				}
			}
			if err := service.PrepareTieredBillingForSelectedGroup(c, info); err != nil {
				return err
			}
		}
		ioReader, err = adaptor.ConvertAudioRequest(c, info, *request.(*dto.AudioRequest))
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}
	}
	resp, err := adaptor.DoRequest(c, info, ioReader)
	if err != nil {
		return types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
	}
	statusCodeMappingStr := c.GetString("status_code_mapping")

	var httpResp *http.Response
	if resp != nil {
		httpResp = resp.(*http.Response)
		if httpResp.StatusCode != http.StatusOK {
			if seed {
				// Ark errors may echo signed media URLs. Keep the status for
				// ordinary retry policies without forwarding or logging the body.
				service.CloseResponseBodyGracefully(httpResp)
				newAPIError = types.NewOpenAIError(errors.New(i18n.T(c, i18n.MsgSeedAudioUpstream)), types.ErrorCodeBadResponseStatusCode, httpResp.StatusCode)
			} else {
				newAPIError = service.RelayErrorHandler(c.Request.Context(), httpResp, false)
			}
			// reset status code 重置状态码
			service.ResetStatusCode(newAPIError, statusCodeMappingStr)
			return newAPIError
		}
	}

	usage, newAPIError := adaptor.DoResponse(c, httpResp, info)
	if newAPIError != nil {
		// Invalid Seed Audio artifacts or usage are gateway failures, not a
		// provider status that the channel may remap to success.
		if !seed || !types.IsSkipRetryError(newAPIError) {
			service.ResetStatusCode(newAPIError, statusCodeMappingStr)
		}
		return newAPIError
	}
	if info.SeedAudio {
		result := usage.(volcengine.SeedAudioUsage)
		service.PostSeedAudioConsumeQuota(c, info, result.DurationMS, result.DeliveryFailed)
		return nil
	}
	if usage.(*dto.Usage).CompletionTokenDetails.AudioTokens > 0 || usage.(*dto.Usage).PromptTokensDetails.AudioTokens > 0 {
		service.PostAudioConsumeQuota(c, info, usage.(*dto.Usage), nil)
	} else {
		service.PostTextConsumeQuota(c, info, usage.(*dto.Usage), nil)
	}

	return nil
}

// Convert a fresh copy on every attempt. Overrides and outbound hooks may
// refine the request but cannot change its model or billing class.
func seedAudioRequest(c *gin.Context, info *relaycommon.RelayInfo, adaptor *volcengine.Adaptor, request dto.Request) (io.Reader, *types.NewAPIError) {
	native, ok := request.(*dto.SeedAudioRequest)
	if !ok {
		var speech dto.SeedSpeechRequest
		if err := common.UnmarshalBodyReusableNoCopy(c, &speech); err != nil {
			return nil, types.NewErrorWithStatusCode(err, types.ErrorCodeInvalidRequest, 400, types.ErrOptionWithSkipRetry())
		}
		speech.AudioRequest = *request.(*dto.AudioRequest)
		var err error
		native, err = adaptor.ConvertSeedSpeech(c, &speech)
		if err != nil {
			return nil, types.NewErrorWithStatusCode(err, types.ErrorCodeInvalidRequest, 400, types.ErrOptionWithSkipRetry())
		}
	}
	kind, err := volcengine.SeedAudioType(c, native)
	if err != nil {
		return nil, types.NewErrorWithStatusCode(err, types.ErrorCodeInvalidRequest, 400, types.ErrOptionWithSkipRetry())
	}
	body, err := common.Marshal(native)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	patched, apiErr := requestplugin.Outbound(c, info, body)
	if apiErr != nil {
		return nil, apiErr
	}
	if len(info.ParamOverride) > 0 {
		patched, err = relaycommon.ApplyParamOverrideWithRelayInfo(patched, info)
		if err != nil {
			return nil, newAPIErrorFromParamOverride(err)
		}
	}
	if len(info.ParamOverride) > 0 || len(info.RequestPluginSteps) > 0 || !bytes.Equal(body, patched) {
		native = &dto.SeedAudioRequest{}
		if err = common.Unmarshal(patched, native); err != nil {
			return nil, types.NewErrorWithStatusCode(err, types.ErrorCodeInvalidRequest, 400, types.ErrOptionWithSkipRetry())
		}
		if final, err := volcengine.SeedAudioType(c, native); err != nil || final != kind || native.Model != info.UpstreamModelName {
			return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioOverride)), types.ErrorCodeInvalidRequest, 400, types.ErrOptionWithSkipRetry())
		}
		body, err = common.Marshal(native)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}
	}
	if apiErr = requestplugin.Egress(c, info, body); apiErr != nil {
		return nil, apiErr
	}
	if apiErr = prepareSeedAudioBilling(c, info, kind); apiErr != nil {
		return nil, apiErr
	}
	info.OutputAudioFormat = native.OutputFormat
	return bytes.NewReader(body), nil
}
