# Plan · Seed-Audio 兼容性开发

**目标**　在 New API 现有的 VolcEngine Adaptor 和同步 Audio Relay 中接入 Doubao Seed Audio 1.5，支持 OpenAI Speech 与方舟原生协议，按运营配置预扣并按实际时长结算。

**当前状态**　T1 至 T8 已完成。[D1 至 D5](261225-SPEC-Seed-Audio%20兼容性开发.md#review) 已确认，[23 项隔离验收](261225-SPEC-Seed-Audio%20兼容性开发.md#results)均已通过。

**需求依据**　[SPEC · 请求与响应契约](261225-SPEC-Seed-Audio%20兼容性开发.md#protocol) · [九步请求流程](261225-SPEC-Seed-Audio%20兼容性开发.md#flow) · [运营定价与额度预留](261225-SPEC-Seed-Audio%20兼容性开发.md#pricing) · [失败处理与费用归属](261225-SPEC-Seed-Audio%20兼容性开发.md#failures) · [验收标准](261225-SPEC-Seed-Audio%20兼容性开发.md#acceptance)

## 实施顺序

| 任务 | 交付结果 | 前置依赖 | 对应验收 |
| --- | --- | --- | --- |
| T1 | 接入双入口和请求 DTO | D1 | AC-01、AC-03、AC-04、AC-05 |
| T2 | 确定每次渠道尝试使用的模型和档位 | T1、D3、D5 | AC-06、AC-07、AC-08 |
| T3 | 声明 Go 计费字段，接通定价读取和保存 | T2、D2 | AC-09、AC-11 |
| T4 | 在现有定价矩阵上完成录价和试算 | T3 | AC-09、AC-10 |
| T5 | 按当前渠道预扣并复用资金会话 | T2、T3 | AC-11、AC-12、AC-13 |
| T6 | 实现方舟协议转换和两种交付方式 | T1、T2、T5、D4 | AC-02、AC-03、AC-05、AC-08、AC-14、AC-15、AC-18 |
| T7 | 用实际时长结算并核对消费日志 | T5、T6 | AC-10、AC-15、AC-16、AC-17、AC-18、AC-19 |
| T8 | 独立 E2E 脚本与既有接口回归 | T4、T7 | AC-01 至 AC-23 |

**T1 前先建立回归基线。** 先在 T8 的同一测试文件中写好 AC-22、AC-23，在改动前版本跑通。固定模型价格、分组倍率、请求、模拟响应及预期账务值，记录基线版本。保留断言贯穿开发，不能用改动后的计费函数计算预期值。

开发阶段用受控 HTTP 上游和固定的音频字节，分别统计生成 POST 与文件 GET。优先扩展合适的现有测试。每项先写能复现缺口的失败用例，再实现并运行相关用例。完成 T7 前，未接通计费的分支不得对外提交付费请求。

## T1　接入双入口和请求 DTO

- [x] 在路由定义（`router/relay-router.go`）中为原生路径接入与 Speech 相同的请求保护链。检查分发中间件（`middleware/distributor.go`）现有的顶层模型提取是否足够，优先复用。验证与视频任务路径共存。
- [x] 在 `RelayFormat`（`relaykit/types/relay_format.go`）、`RelayMode`（`relay/constant/relay_mode.go`）和 `RelayInfo`（`relay/common/relay_info.go`）中接入原生协议。保留下游格式，禁止将原生请求误派给普通文本处理器。
- [x] 扩展 `AudioRequest`（`relaykit/dto/audio.go`），在同一模块新增 `SeedAudioRequest`（`relaykit/dto/seed_audio.go`）。分别表达素材角色、音频配置、字幕、分轨和翻配。可选标量用指针保留显式零值。按模块边界使用 JSON 包装函数。
- [x] 扩展请求解析（`relay/helper/valid_request.go`）。公共阶段只校验入口契约。兼容入口的 Seed Audio 专有校验留至 T2 模型识别后，避免传统 TTS 受到限制。

**验证**　覆盖两种合法请求、原生无文本翻配、缺模型、未授权、素材超限和显式零。扩展 RelayMode 测试（`relay/constant/relay_mode_test.go`），验证任务路径不变。独立构建 relaykit。

## T2　把模型映射放在本次预扣前

- [x] 在 Relay 控制器（`controller/relay.go`）中区分 Speech、原生音频和其他请求。仅将这两个入口的计费安排到渠道选择之后。保留失败退款处理，防止循环外和循环内各预扣一次。
- [x] 先执行 `getChannel`，再初始化当前渠道。首次选渠依赖 `ChannelMeta == nil`，提前初始化会改变首选渠道。复制原始 DTO 后调用 `ModelMappedHelper`（`relay/helper/model_mapped.go`），避免后续再次初始化覆盖映射结果。
- [x] 在 `AudioHelper`（`relay/audio_handler.go`）和 `seedAudioRequest` 之间共享本次尝试的模型识别结果。保留客户名、计费名、上游名。传统模型继续走原有定价、协议和响应处理。
- [x] 统一从两种请求提取计费档位，拒绝矛盾角色。请求覆盖、插件或透传如能改变计费条件，发送前必须再次比对最终请求。条件不一致时重新定价并补足预留，或在发送前拒绝。

**验证**　使用两个独立上游，分别断言实际到达的模型名、渠道地址和请求参数。覆盖首次选渠、两级映射、循环映射、重试切换及 D5 中的冲突情形。

## T3　复用用量表达式和定价存储

先通读仓库的计费规则与表达式约定，核对用量字段、额度换算、预扣和结算安全约束。若修改协议或插件相关范围，遵守仓库对应的额外约定。

- [x] 在 `setting/billing_setting/seed_audio.go` 中集中定义 Seed Audio 模型识别、`audio_type` 枚举、`seconds` 数量字段和试算用例。使用已有 UsageSchema 结构，无需注册任务插件。数值字段描述为“音频生成单价”，单位与描述分离。
- [x] 接入管理端定价快照（`model/model_pricing_config.go`）和公开价格查询（`model/pricing.go`）。对明确的别名解析相同 Schema，保持对外名独立售价，按 D5 处理歧义。读取与运行时使用一致的解析规则。
- [x] 保存时复用用量表达式校验（`setting/billing_setting/tiered_billing.go`）检查字段、合法枚举组合、上下限和费用。继续使用模型级 `tiered_expr` 和 `billing_expr`，保留管理员已有覆盖。不得为表中测试数字设置生产默认价。
- [x] 检查未配置、显式零价、旧倍率和不兼容表达式。只对已识别的 Seed Audio 启用该计量方式，保留普通同步价格入口（`relay/helper/price.go`）拒绝任务用量表达式的保护。

**验证**　分别用正式模型名和别名执行读取、保存、刷新、预览。验证混用 `u()` 与 Token、未声明字段、负价和模型冲突都无法造成错误扣款。

## T4　接通运营录价、试算与展示

- [x] 按仓库前端约定读取项目 shadcn-ui 技能及既有组件调用点。核对模型定价面板（`web/src/features/system-settings/models/model-pricing-sheet.tsx`）是否能直接用 Go 返回的 Schema 选择现有编辑器。
- [x] 复用用量定价编辑器（`web/src/features/system-settings/models/task-usage-pricing-editor.tsx`）、定价矩阵（`web/src/features/system-settings/models/task-pricing-matrix.tsx`）和表达式生成器（`web/src/features/pricing/lib/task-expr.ts`）。按 D3 生成有效组合，支持额外加收。
- [x] 按 D2 在展示和输入边界完成分钟与秒、展示币种与 USD 的转换。校验循环小数单价的精度，避免保存后反复除以 60。同步检查费用试算、价格页和日志显示。不得改变其他按秒计价模型。
- [x] 如需新增 UI 文案，补齐七种语言并使用项目通用数值和货币格式化工具。

**验证**　用 [固定样例](261225-SPEC-Seed-Audio%20兼容性开发.md#fixtures) 在编辑器录价、保存、回显、再保存，核对有效价格不漂移。对比相同倍率下的前端试算和后端实际金额。检查 Seedance 的既有矩阵表现。

## T5　按每次尝试预扣

- [x] 在同步计费入口（`relay/request_billing.go`）附近实现 Seed Audio 专属预估分支。非分轨填 360 秒，分轨填 2,160 秒。以有效表达式和本次生效分组计算预留，确保付费请求按方案实际预扣。
- [x] 参考任务计费（`relay/relay_task.go`）的用量求值方式，保存表达式、档位、用量、倍率与 QuotaPerUnit 快照。用量表达式直接返回 USD，不能套用 Token 计价中的百万分之一。保留非负、有限、上限和溢出检查。
- [x] 调用 `PreConsumeBilling`（`service/billing.go`）。首次创建 BillingSession，重试复用 `ReserveBeforeSubmit`（`service/billing_session.go`）仅补足差额。避免使用上次的分组、价格或用量，避免与现有切组补扣重复执行。
- [x] 复用统一的额度转换及 Checked 版本。预扣饱和必须阻止发送，保留 QuotaClamp 审计信息。覆盖免费转付费、钱包、订阅、令牌限额及余额不足。

**验证**　扩展请求计费测试（`relay/request_billing_test.go`），逐笔核对 [预扣及重试样例](261225-SPEC-Seed-Audio%20兼容性开发.md#fixtures)。余额不足或定价错误时，受控上游收到的本次请求数必须为零。

## T6　复用 VolcEngine Adaptor 交付结果

- [x] 在 `VolcEngine Adaptor`（`relay/channel/volcengine/adaptor.go`）中让本次识别结果贯穿转换、URL、鉴权、发送与响应。Seed Audio 在传统 TTS 凭证解析前分流。在 `relay/channel/volcengine/seed_audio.go` 中处理专用转换与响应，避免修改所有渠道的公共接口。
- [x] 按 D1 和 [SPEC 的协议契约](261225-SPEC-Seed-Audio%20兼容性开发.md#protocol) 测试两种下游请求的最终 JSON。验证渠道 BaseURL、密钥隔离、原生扩展字段和实际音频格式。
- [x] 解析原生响应，分别保留可交付的原始 JSON 和受校验的计费用量。原生分支不下载文件。兼容分支仅下载单个有效音轨，复用受保护下载入口（`service/download.go`），限制大小、超时和响应类型，禁止向文件地址转发生成密钥。
- [x] 写出成功响应前完成必要的下载及校验。下载失败参考 `Replicate`（`relay/channel/replicate/adaptor.go`）返回普通错误。已完整取得文件后写入失败参考 `OpenAI TTS`（`relay/channel/openai/audio.go`）保留用量。按 D4 处理异常用量。

**验证**　分别模拟上游非成功状态、错误 JSON、异常用量、下载超时、意外多轨和客户端写入失败。断言生成次数、下载次数、响应状态、返回字节、退款及是否重复收费。

## T7　结算与对账

- [x] 在现有 Audio Token 和文本分流之前调用 `service/quota.go` 中的 `PostSeedAudioConsumeQuota`。以实际原始毫秒数除以 1,000 得到计费秒数，禁止取整秒、改用后处理时长或再次乘以轨数。
- [x] 复用表达式结算（`pkg/billingexpr/settle.go`）的用量金额换算方式。将实际时长传入成功尝试冻结的表达式。用统一结算服务（`service/billing.go`）处理资金差额、消费统计及失败审计，不另建账本。
- [x] 复用 `service/log_info_generate.go` 中的日志生成逻辑，扩展消费日志的 `Other` 字段，记录档位、预估和实际时长、价格依据、最终额度。保留管理员可见的饱和标记和提交结果未知等异常信息。不得记录可用密钥和签名 URL。
- [x] 验证正常结算、结算失败和提交结果未知三条路径。已结算的请求不能再次退款，资金异常不能导致重发生成请求。

**验证**　覆盖两入口同价、请求途中改价、零 Token、毫秒边界、三轨总时长、分组倍率和额外加收。核对服务层结算测试（`service/tiered_settle_test.go`）中的既有行为。

## T8　集成验证与交付

**AC-21 至 AC-23 独立入口**　在 `e2e/seed_audio_test.go` 中用 `TestSeedAudioE2E` 组织四个子测试。从仓库根目录运行整套，第二条命令可单独运行旧模型回归。

```sh
go test ./e2e -run '^TestSeedAudioE2E$' -count=1 -v
go test ./e2e -run '^TestSeedAudioE2E$/(ChatRegression|SpeechRegression)$' -count=1 -v
```

| 子测试 | 上游固定响应 | 关键断言 |
| --- | --- | --- |
| SeedAudioSpeech | 方舟 JSON 和本地 WAV | 生成一次，下载一次，按原始时长结算 |
| SeedAudioNative | 相同方舟 JSON | 生成一次，零下载，产物完整，与兼容入口同价 |
| ChatRegression | Chat JSON，固定输入与输出 Token 数 | 命中原文本渠道，按既有 Token 定价结算 |
| SpeechRegression | 24 kHz、16 位、单声道 PCM，48,000 字节 | 保留 alloy 和 speed，按既有音频规则结算 |

- [x] 参考现有 HTTP 网关测试（`router/provider_plugin_relay_test.go`）和 E2E 隔离环境（`e2e/doc_parse_test.go`），用临时数据库和测试配置启动真实 Relay 路由。把测试渠道 BaseURL 指向本地生成服务，仅允许访问本次测试的本地服务。
- [x] 四个子测试各发送一次带令牌的 HTTP 请求。不得直接调用 Handler 或 Adaptor，不手工注入鉴权、选渠、映射或计费结果。模拟方舟、文件、Chat、Speech 服务分别计数，任一意外调用均判失败。生成服务在响应前记录预扣状态。
- [x] 按 [SPEC 的独立 E2E 验收](261225-SPEC-Seed-Audio%20兼容性开发.md#e2e) 逐请求核对上游请求体、客户端响应、净扣款和日志。整套运行时四个子测试共用同一网关和配置，每次取独立的前后差值，单独运行时不依赖其他用例。对异步入账或日志使用有超时的条件等待。失败时输出脱敏的期望值和实际值。用测试清理钩子恢复全局配置并释放资源。

以下命令用于回归，从仓库根目录开始。先运行相关用例，再运行模块回归。

```sh
(cd relaykit && GOWORK=off go build ./... && GOWORK=off go test ./...)
go test ./router ./middleware ./controller ./relay/... ./service ./model ./setting/billing_setting ./pkg/billingexpr ./common
(cd web && bun run test src/features/system-settings/models src/features/model-pricing src/features/pricing src/features/usage-logs)
(cd web && bun run typecheck)
(cd web && bun run lint)  # 对照下方确认的 main 基线单独判定
(cd web && bun run build)
git diff --check
```

- [x] 使用受控 HTTP 服务执行两种入口、四档收费和重试失败矩阵。对照 SPEC 逐条记录可复现的输入、断言和结果，保留脱敏证据。
- [x] 回归传统 OpenSpeech、其他 OpenAI Speech、转写、翻译、普通文本、Seedance 创建和查询。检查对外模型别名、原生路径以及计费配置升级前后的兼容性。
- [x] 若实现涉及数据库行为，按仓库约定在真实 SQLite、MySQL、PostgreSQL 实例上执行验证，记录版本、命令及结果。若涉及迁移，补齐新库、升级与重复启动验证。
- [x] 已保留隔离环境的渠道映射和定价夹具。本次无生产变更。正式上线前须另行保存目标环境受影响的渠道映射和定价配置。需要回退时先停止分发新模型，等待在途请求完成对账，恢复原配置及原版本。保留既有消费记录。

**交付条件**　D1 至 D5 已有结论，AC-01 至 AC-23 有验证记录。未验证项需明确标注原因，文档完成不代表功能已通过验收。

<a id="verification"></a>

## 验收结果与复跑

本地分支 `feat/seed-audio-1-5` 从 `main@d59561fd6` 建立。基线先执行 ChatRegression 和 SpeechRegression，再接入新模型。[验收记录](261225-SPEC-Seed-Audio%20兼容性开发.md#results) 逐项列出了输入、调用次数和账务差值。

### 验证范围

1. **后端**　上方计划命令、`go test ./...`、`go test ./e2e -count=2`、`go test -race ./e2e -run '^TestSeedAudio' -count=1` 均通过。根模块 51 个有测试的包通过，relaykit 关闭工作区后构建和测试通过。
2. **前端**　四个相关目录的 952 项测试通过。另在 web 目录执行 `bun run test`，244 个文件共 3,006 项通过。`bun run typecheck` 和 `bun run build` 通过。复用现有模型定价面板、矩阵、试算、价格卡和日志表格。新增冲突提示和七种语言文案。
3. **静态检查**　用户确认以改动文件零错误、全站相对 main 零新增为准。相同依赖下，`bun run lint` 在干净 main 和功能分支都返回非零，错误数分别为 294 和 292。去除位置行列号后按文件、规则、消息及出现次数比较，新增为零。改动文件单独运行 oxlint 通过。额外运行 `bun run format:check`，两边报告相同的 20 个未改动文件。`git diff --check` 通过。
4. **接口保护**　新入口沿用 Speech 的 TokenAuth、模型授权、限流与分发。回归覆盖缺少令牌、模型拒绝和限流。控制台访问令牌范围测试通过。未改登录、会话或凭证存储。核对范围包括 OWASP ASVS 5.0.0 及认证、会话管理和 REST 接口安全要求。
5. **实现边界**　为兼容已有 TTS，使用嵌入 AudioRequest 的 SeedSpeechRequest，在映射命中后才解析扩展参数。最终请求体在预扣前复验。网关限制方舟 JSON 为 4 MiB，文件为 64 MiB，文件下载超时 60 秒。原生响应保留原始 JSON。隔离验收以本地 HTTP 服务模拟供应商。

### 数据库矩阵

每次使用独立空库，执行项目已有的主库和日志初始化。两个测试分别验证定价读取、保存、刷新、冲突，以及四个真实网关场景。没有变更表结构、迁移、驱动或 SQL 方言。

| 实例 | TestSeedAudioPricing | TestSeedAudioE2E |
| --- | --- | --- |
| SQLite 3.50.4 | 通过 | 四项通过 |
| MySQL 26.10.0 | 通过 | 四项通过 |
| PostgreSQL 19.0 | 通过 | 四项通过 |

测试默认设置 `SQL_DSN=local` 并使用临时 SQLite 文件。三库实测用 Go overlay 仅替换该行中的连接串，保持所有断言不变。MySQL 和 PostgreSQL 临时实例仅通过本地 Unix socket 连接。下方复跑时用 `d` 表示临时目录，每条命令分别为每个引擎及每个测试创建新库和 overlay。

```sh
go test -overlay "$d/$engine.json" ./e2e -run '^TestSeedAudioPricing$' -count=1 -v -timeout 60s
go test -overlay "$d/$engine.json" ./e2e -run '^TestSeedAudioE2E$' -count=1 -v -timeout 60s
```

生成单次 overlay 的方法如下。先把 `engine` 设为 `sqlite`、`mysql` 或 `postgres`，把 `dsn` 设为 `local` 或对应的一次性空库连接串。使用测试专用连接串，不连接生产环境。

```sh
python3 - "$d" "$engine" "$dsn" <<'PY'
import json, pathlib, sys
directory, engine, dsn = sys.argv[1:]
source = pathlib.Path("e2e/seed_audio_test.go").resolve()
copy = pathlib.Path(directory, engine + ".go").resolve()
old = 't.Setenv("SQL_DSN", "local")'
assert source.read_text().count(old) == 1
copy.write_text(source.read_text().replace(old, 't.Setenv("SQL_DSN", ' + json.dumps(dsn) + ')'))
copy.with_suffix(".json").write_text(json.dumps({"Replace": {str(source): str(copy)}}))
PY
```

### 交付边界

隔离夹具（`e2e/seed_audio_test.go`）保存了测试渠道、两级映射、别名独立价、正式 ID 对照价、分组倍率和令牌限额。配置通过清理钩子恢复，测试价格未写入默认价。本次仅交付本地功能分支，无生产配置改写或上线操作。正式发布时按 T8 保存目标环境配置并保留原消费记录。
