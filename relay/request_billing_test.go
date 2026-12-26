package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A stream the upstream ends without a single event is refunded only on a
// channel that does not charge such failures, and it is logged even with
// error logs off.
func TestWaiveEmptyStreamFailure(t *testing.T) {
	require.NoError(t, i18n.Init())
	database := setupRelayChannelDB(t)
	require.NoError(t, database.AutoMigrate(&model.Log{}, &model.User{}))
	previousLogDB, previousRedis := model.LOG_DB, common.RedisEnabled
	previousErrorLog, previousTimeout := constant.ErrorLogEnabled, constant.StreamingTimeout
	model.LOG_DB, common.RedisEnabled = database, false
	constant.ErrorLogEnabled, constant.StreamingTimeout = false, 30
	t.Cleanup(func() {
		model.LOG_DB, common.RedisEnabled = previousLogDB, previousRedis
		constant.ErrorLogEnabled, constant.StreamingTimeout = previousErrorLog, previousTimeout
	})

	stream := func(body string, noCharge bool) (*gin.Context, *relaycommon.RelayInfo) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}
		info.ChannelSetting.NoChargeEmptyFailure = noCharge
		helper.StreamScannerHandler(c, &http.Response{Body: io.NopCloser(strings.NewReader(body))}, info, func(string, *helper.StreamResult) {})
		return c, info
	}

	t.Run("no-charge channel fails with the upstream message and logs it", func(t *testing.T) {
		c, info := stream(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`+"\n", true)

		apiErr := WaiveEmptyStreamFailure(c, info)

		require.NotNil(t, apiErr)
		assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
		assert.Equal(t, types.ErrorCodeEmptyResponse, apiErr.GetErrorCode())
		assert.Contains(t, apiErr.Error(), "Overloaded")
		assert.False(t, types.IsSkipRetryError(apiErr), "nothing reached the client, so another channel may answer")
		service.RecordRelayErrorLog(c, 1, apiErr, info)
		var log model.Log
		require.NoError(t, database.Where("type = ?", model.LogTypeError).Last(&log).Error)
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
		assert.Equal(t, true, other["empty_failure"])
	})

	t.Run("charging channel settles as before with the log marked", func(t *testing.T) {
		c, info := stream("", false)

		assert.Nil(t, WaiveEmptyStreamFailure(c, info))
		other := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 0, 0, 1).Snapshot()
		assert.Equal(t, true, other["empty_failure"])
		assert.Equal(t, "error", other["stream_status"].(map[string]any)["status"])
	})

	t.Run("stream with an event is charged", func(t *testing.T) {
		c, info := stream("data: {\"type\":\"message_start\"}\n", true)

		assert.Nil(t, WaiveEmptyStreamFailure(c, info))
	})

	t.Run("final chunk already sent to the client stops retries", func(t *testing.T) {
		c, info := stream("", true)
		helper.Done(c)

		apiErr := WaiveEmptyStreamFailure(c, info)

		require.NotNil(t, apiErr)
		assert.True(t, types.IsSkipRetryError(apiErr))
	})
}

func TestSeedAudioReservation(t *testing.T) {
	require.NoError(t, i18n.Init())
	db := setupRelayChannelDB(t)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}))
	saved := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(k, v string) error { saved[k] = v; return nil }))
	unit, redis, batch, ratios := common.QuotaPerUnit, common.RedisEnabled, common.BatchUpdateEnabled, ratio_setting.GroupRatio2JSONString()
	common.QuotaPerUnit, common.RedisEnabled, common.BatchUpdateEnabled = 100, false, false
	t.Cleanup(func() {
		common.QuotaPerUnit, common.RedisEnabled, common.BatchUpdateEnabled = unit, redis, batch
		require.NoError(t, config.GlobalConfig.LoadFromDB(saved))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(ratios))
	})
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"billing_setting.billing_mode": `{"voice-pro":"tiered_expr"}`, "billing_setting.billing_expr": `{"voice-pro":"tier(\"base\", u(\"seconds\") * 1 / 60)"}`}))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"free":0,"a":1,"b":1.3333333333333333,"c":0.8333333333333334}`))
	for _, tc := range []struct {
		name    string
		budget  int
		success bool
	}{{"settled", 1000, true}, {"refunded", 1000, false}, {"insufficient top-up", 700, false}} {
		t.Run(tc.name, func(t *testing.T) {
			user := model.User{Username: tc.name, AffCode: tc.name[:3], Quota: tc.budget}
			require.NoError(t, db.Create(&user).Error)
			token := model.Token{Key: tc.name, UserId: user.Id, RemainQuota: tc.budget}
			require.NoError(t, db.Create(&token).Error)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/audio/speech", nil)
			info := &relaycommon.RelayInfo{OriginModelName: "voice-pro", UserId: user.Id, TokenId: token.Id, TokenKey: token.Key, UserGroup: "default"}
			info.UserSetting.BillingPreference = "wallet_only"
			info.UserSetting.QuotaWarningEnabled = common.GetPointer(false)
			check := func(reserved int) {
				require.NoError(t, db.First(&user, user.Id).Error)
				require.NoError(t, db.First(&token, token.Id).Error)
				assert.Equal(t, tc.budget-reserved, user.Quota)
				assert.Equal(t, tc.budget-reserved, token.RemainQuota)
			}
			for i, group := range []string{"free", "a", "a", "b", "c"} {
				info.UsingGroup = group
				apiErr := prepareSeedAudioBilling(c, info, "generation")
				if tc.budget < 800 && group == "b" {
					require.NotNil(t, apiErr)
					check(600)
					break
				}
				require.Nil(t, apiErr)
				check([]int{0, 600, 600, 800, 800}[i])
			}
			if tc.success {
				require.NoError(t, service.SettleBilling(c, info, 300))
				require.NoError(t, service.SettleBilling(c, info, 300))
			}
			info.Billing.Refund(c)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			require.NoError(t, service.WaitBillingRefunds(ctx))
			if tc.success {
				check(300)
			} else {
				check(0)
			}
		})
	}
}
