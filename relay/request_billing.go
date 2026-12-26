package relay

import (
	"errors"
	"math"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

// PrepareRequestBilling estimates and reserves one request's charge. Transports
// provide the current request body through BodyStorage or BillingRequestInput;
// channel retries retain the resulting billing session and pricing snapshot.
func PrepareRequestBilling(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	meta := &types.TokenCountMeta{TokenType: types.TokenTypeTokenizer}
	if info.Request != nil && constant.CountToken {
		meta = info.Request.GetTokenCountMeta()
	} else {
		// Avoid building CombineText when only the pricing quantities are needed.
		switch request := info.Request.(type) {
		case *dto.GeneralOpenAIRequest:
			meta.MaxTokens = int(max(lo.FromPtr(request.MaxTokens), lo.FromPtr(request.MaxCompletionTokens)))
		case *dto.OpenAIResponsesRequest:
			meta.MaxTokens = int(lo.FromPtr(request.MaxOutputTokens))
		case *dto.ClaudeRequest:
			meta.MaxTokens = int(lo.FromPtr(request.MaxTokens))
		case *dto.ImageRequest:
			meta = request.GetTokenCountMeta()
		}
	}

	tokens, err := service.EstimateRequestToken(c, meta, info)
	if err != nil {
		if service.IsMediaInputError(err) {
			return types.NewError(err, types.ErrorCodeCountTokenFailed, types.ErrOptionWithStatusCode(http.StatusBadRequest), types.ErrOptionWithSkipRetry())
		}
		return types.NewError(err, types.ErrorCodeCountTokenFailed)
	}
	info.SetEstimatePromptTokens(tokens)

	priceData, err := helper.ModelPriceHelper(c, info, tokens, meta)
	if err != nil {
		return types.NewError(err, types.ErrorCodeModelPriceError, types.ErrOptionWithStatusCode(http.StatusBadRequest))
	}
	if priceData.FreeModel {
		logger.LogInfo(c, common.LogText("model %s is free, skipping pre-consume", info.OriginModelName))
		return nil
	}
	return service.PreConsumeBilling(c, priceData.QuotaToPreConsume, info)
}

// RefundFailedRequestBilling applies the common final-failure policy after all
// eligible attempts have ended. A settled BillingSession never refunds again.
func RefundFailedRequestBilling(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) *types.NewAPIError {
	if apiErr == nil {
		return nil
	}
	apiErr = service.NormalizeViolationFeeError(apiErr)
	if info.Billing != nil {
		info.Billing.Refund(c)
	}
	service.ChargeViolationFeeIfNeeded(c, info, apiErr)
	return apiErr
}

// WaiveEmptyStreamFailure 只保留上游一条 SSE 事件都未发送时原有的报错和重试逻辑。
// 收到过事件但无输出的请求仍须正常响应，由 service.settleUsageQuota 判断是否免扣费。
func WaiveEmptyStreamFailure(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	if !info.ChannelSetting.NoChargeEmptyFailure || !info.StreamStatus.EndedWithoutEvent() {
		return nil
	}
	message := i18n.T(c, i18n.MsgRelayUpstreamNoOutput)
	if text := info.StreamStatus.NonEventText(); text != "" {
		detail := text
		var errResponse dto.GeneralErrorResponse
		if common.UnmarshalJsonStr(text, &errResponse) == nil {
			if msg := errResponse.ToMessage(); msg != "" {
				detail = msg
			}
		}
		message += ": " + detail
	}
	var options []types.NewAPIErrorOptions
	if info.StreamStatus.WroteAfterNoEvent(c.Writer.Size()) {
		options = append(options, types.ErrOptionWithSkipRetry())
	}
	return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCodeEmptyResponse, http.StatusBadGateway, options...)
}

// Seed Audio uses the external name's own sales price. The mapped ID selects
// the protocol only. A retry replaces the quote but keeps the funds session.
func prepareSeedAudioBilling(c *gin.Context, info *relaycommon.RelayInfo, kind string) *types.NewAPIError {
	name := info.OriginModelName
	expr, ok := billing_setting.GetBillingExpr(name)
	if !ok || billing_setting.GetBillingMode(name) != billing_setting.BillingModeTieredExpr || billing_setting.ValidateSeedAudioPrice(expr) != nil {
		return types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioPrice)), types.ErrorCodeModelPriceError, 400, types.ErrOptionWithSkipRetry())
	}
	seconds := billing_setting.SeedAudioMaxSeconds(kind)
	group := helper.HandleGroupRatio(c, info)
	snap := &billingexpr.BillingSnapshot{
		BillingMode: billing_setting.BillingModeTieredExpr, ModelName: name, ExprString: expr, ExprHash: billingexpr.ExprHashString(expr),
		GroupRatio: group.GroupRatio, QuotaPerUnit: common.QuotaPerUnit, ExprVersion: billingexpr.ExprVersion(expr), TaskUsageBilling: true,
		UsageFacts: map[string]any{"audio_type": kind, "seconds": float64(seconds)},
	}
	result, err := billingexpr.ComputeTieredQuotaWithRequest(snap, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: snap.UsageFacts})
	info.QuotaClamp = result.Clamp
	if err != nil || result.ActualQuotaBeforeGroup < 0 || math.IsNaN(result.ActualQuotaBeforeGroup) || group.GroupRatio < 0 {
		return types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgSeedAudioPrice)), types.ErrorCodeModelPriceError, 400, types.ErrOptionWithSkipRetry())
	}
	quota := result.ActualQuotaAfterGroup
	snap.EstimatedQuotaBeforeGroup, snap.EstimatedQuotaAfterGroup, snap.EstimatedTier = result.ActualQuotaBeforeGroup, quota, result.MatchedTier
	info.TieredBillingSnapshot = snap
	info.PriceData = hosttypes.PriceData{GroupRatioInfo: group, Quota: quota, QuotaToPreConsume: quota, FreeModel: quota == 0 && info.Billing == nil}
	info.ForcePreConsume = true
	if quota == 0 && info.QuotaClamp == nil {
		return nil
	}
	return service.PreConsumeBilling(c, quota, info)
}
