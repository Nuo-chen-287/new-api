# SPEC · Seed-Audio 兼容性开发

New API 接入 Doubao Seed Audio 1.5，提供 OpenAI Speech 和火山方舟原生两个同步入口，按模型原始输出时长结算。

**状态**　D1 至 D5 已确认，AC-01 至 AC-23 均已通过隔离验收。

[五项决策](#review) · [协议契约](#protocol) · [九步请求流程](#flow) · [运营定价](#pricing) · [失败处理](#failures) · [验收标准](#acceptance) · [计费样例](#fixtures) · [验收记录](#results)

## 目标与约束

两种入口共用同步 Audio Relay。客户可以用现有的 OpenAI 语音合成接口获取单个音频文件，也可以用方舟原生接口获取多音轨、字幕和视频。两种入口均不支持流式生成，无需客户端轮询。相同业务条件、价格和实际用量应产生相同的消费额度。

- 沿用 VolcEngine 渠道、现有 ApiType 和 Adaptor。传统火山 TTS 继续走 OpenSpeech，音频转写、翻译、普通文本和视频任务的协议、定价、重试行为保持不变。
- 运营在渠道中配置对外模型、分组和模型映射，按对外模型独立设置售价。网关根据最终上游模型选择协议。
- 复用现有的计费表达式、定价矩阵、`BillingSession` 和消费日志。无需新增通用计费注册机制、任务插件或独立消费日志表，也无需修改 Doubao JS 插件。
- 本期不新增渠道类型、异步任务、结果存储或恢复接口。保留已有视频任务路由 `/api/v3/contents/generations/tasks`。

<a id="review"></a>

## 已确认的五项决策

| 编号 | 问题 | 本版决定 | 影响 |
| --- | --- | --- | --- |
| D1 | OpenAI 参数如何兼容？ | 支持方舟音色 ID 和素材引用，裸音色 ID 补 `speaker://`，保留合法前缀。未配置映射的 OpenAI 预设音色、无法无损换算的 `speed`、不支持的格式和流式请求返回 400。支持 `speech_rate`。缺省格式按方舟 WAV | AC-03、AC-04 |
| D2 | 运营按什么单位录价？ | 按分钟录入和展示，内部 `seconds` 保留小数秒。保存、回显、试算与实际扣费统一换算，表达式以美元求值 | AC-09、AC-10、AC-16 |
| D3 | 文生与无视频参考是否同价？ | 合并为 `generation`，共四档 | AC-07、AC-09、AC-16 |
| D4 | 成功响应中用量缺失、为零或越界时如何处理？ | 有产物但无可信用量时，在写回前返回不可重试的 502，记异常并释放未结算预留。平台承担这类上游成本。禁止按最大时长直接收费 | AC-18 |
| D5 | 同一别名跨渠道映射到两种计量方式时怎么办？ | 同为 Seed Audio 的渠道允许重试并重新计价。别名同时指向传统 TTS 和 Seed Audio 时，配置端提示冲突，运行时阻止跨计量方式发出第二次生成。明确配置的别名售价优先，缺价时拒绝发送 | AC-06、AC-11、AC-13 |

<a id="protocol"></a>

## 请求与响应契约

| 客户端入口 | 请求与能力 | HTTP 200 响应 |
| --- | --- | --- |
| `POST /v1/audio/speech` | `AudioRequest` 的 Seed Audio 兼容子集。支持文本、参考音频、参考图片、参考视频及音视频联合参考 | 单音轨二进制文件，`Content-Type` 与音频格式一致 |
| `POST /api/v3/contents/generations` | `SeedAudioRequest`，通过 `content[]`、配置及 `include` 指定生成任务和附加产物。支持上述能力、音频分轨和视频翻配 | 完整原生 JSON，保留实际返回的 `id`、`model`、`content`、配置、`usage` 及扩展字段 |

**上游协议**　两种入口均向供应商发送方舟原生音频生成请求，默认地址为 `https://ark.cn-beijing.volces.com/api/v3/contents/generations`。自定义渠道可以填写服务根地址、带 `/api/v3` 的地址或完整生成地址，网关只拼接一次生成路径。客户端使用 New API 令牌，网关向供应商发送该渠道的 Bearer 密钥。

<a id="fields"></a>

### OpenAI 兼容字段

| 兼容请求字段 | 上游字段或行为 |
| --- | --- |
| `model`、`input` | 使用渠道最终上游模型名，文本写入 `content[]` 的 `text` 项 |
| `voice`、`audio_urls` | 写入 `audio_url` 项，角色为 `reference_audio`。合计不超过 6 项，保留素材引用顺序 |
| `image_url`、`video_url` | 分别对应 `reference_image` 和 `reference_video`。图片至多一张且与音视频参考互斥，参考视频至多一段 |
| `response_format`、`watermark` | 对应 `output_format`、`watermark`。支持 `wav`、`mp3`、`pcm`、`ogg_opus` |
| `sample_rate`、`speech_rate`、`loudness_rate`、`pitch_rate` | 写入 `audio_config` 同名字段。保留显式零和缺省的区别，遵守格式与采样率约束 |

分轨和翻配必须使用原生入口。兼容入口收到这些请求时在提交前返回 400，不截断多音轨也不打包 ZIP。

### 原生任务与产物

| 任务 | `content[]` 与配置 | 交付内容 |
| --- | --- | --- |
| 文本和多模态参考生成 | 一条文本，可附 `reference_audio`、`reference_image` 或 `reference_video`。音频和视频可以组合，图片单独使用 | `content.audios` 中的单音轨。参考视频可通过 `include` 请求合成视频 |
| 音频分轨 | 一条分轨要求和一段 `separate_audio` 音频 | `content.audios[]` 中的各音轨，保留各自的 `url`、`type` 和 `description` |
| 视频翻配 | 仅一段 `dubbing_video` 视频，必填 `dubbing_config.target_language`，不传文本 | 目标语言音频。通过 `include` 请求 `video_url`、`subtitles.srt` 和 `subtitles_source.srt` 时，保留合成视频、译文字幕和源字幕 |

<a id="flow"></a>

## 九步请求流程

```mermaid
flowchart TD
    O["OpenAI 入口"] --> R["1 路由匹配"]
    N["方舟原生入口"] --> R
    R --> M["2 鉴权、限流、分发"]
    M --> V["3 按下游协议解析 DTO"]
    V --> I["4 创建 RelayInfo"]
    I --> C["5 确认渠道、复制请求、执行模型映射"]
    C --> P["6 转换并校验最终请求、查价、预留额度"]
    P -->|额度足够| A["7 VolcEngine Adaptor 发送方舟请求"]
    P -->|校验或预留失败| F["终止请求，释放尚未结算的预留"]
    A --> U["8 校验产物和用量"]
    U -->|原生| J["返回完整 JSON"]
    U -->|OpenAI| D["下载单个音频"]
    D -->|成功| B["写入音频二进制"]
    U -->|音轨或计费用量无效，返回 502| F
    U -->|上游错误| E{"现有策略允许重试？"}
    D -->|下载失败| E
    E -->|是，重新选渠道| C
    E -->|否| F
    J --> S["9 实际时长计价、结算、写日志"]
    B --> S
```

入口鉴权、限流或参数校验失败时终止请求。**第 5 至 8 步按渠道尝试执行，第 9 步只结算一次。** 下载与写回失败的处理见[失败处理](#failures)。

### 第 1 至 4 步 · 接收请求

| 步骤 | 输入 | 处理结果 |
| --- | --- | --- |
| 1. Router | 方法与路径 | 匹配现有 OpenAI Audio 或新增 Seed Audio 路由，控制器按该路由选择下游 RelayFormat |
| 2. Middleware | HTTP 请求及令牌 | 复用负载检查、TokenAuth、模型限流、Distribute。读取顶层 `model`，按分组和 Ability 选择首选渠道，保存映射等配置 |
| 3. 请求解析 | 原始 JSON 与下游协议 | 兼容入口按 `AudioRequest` 读取，原生入口按 `SeedAudioRequest` 读取。先校验通用结构，待模型映射完成后再校验 Seed Audio 专属字段 |
| 4. RelayInfo | DTO 与请求上下文 | 保留原始请求、下游格式、用户、令牌、分组和开始时间。后续尝试共享同一请求的资金会话 |

### 第 5 至 7 步 · 选渠、预扣与发送

5. **确认渠道和模型。** 首次使用 `Distribute` 选定的渠道。初始化渠道信息，复制原始 DTO，沿 `ModelMapping` 解析至链尾。每次尝试只做一次完整映射。两个入口均检查渠道和最终模型 ID，只有 `doubao-seed-audio-1-5-261128` 命中本版 Seed Audio 适配，不根据 `ep-…` 猜测模型。
6. **转换请求并预扣。** `AudioHelper` 在识别模型后进入 `seedAudioRequest`。兼容入口通过 `SeedSpeechRequest` 读取扩展字段，转换成原生 `content[]` 和 `audio_config`，原生入口保留请求结构。校验最终请求，按档位最大时长预留额度，冻结本次表达式、用量、倍率和额度换算基数。重试复用同一资金会话，涨价先补足差额，降价留待结算。其他接口沿用原有预扣时机。
7. **发送方舟请求。** `VolcEngine Adaptor` 使用当前渠道的 BaseURL 和密钥，向音频生成接口同步发送已校验的 JSON。切换渠道时重新从原始请求开始，不沿用前一渠道的请求体或凭证。

**映射示例**　渠道对外提供 `doubao-seed-audio-1-5`，将其映射到 `doubao-seed-audio-1-5-261128`。客户权限、重新选渠和售价查询使用对外短名，协议识别和上游请求使用带日期的完整 ID。若使用 `voice-pro` 等别名，同样需要为该别名配置售价。

### 第 8 至 9 步 · 交付与结算

8. **交付产物。** 校验方舟响应中的音轨、链接和 `usage.duration_ms`。原生入口直接交付完整 JSON。兼容入口确认只有一个有效音轨后，下载 `content.audios[0].url` 并写回文件，下载时不携带生成密钥。网关限制响应 JSON 为 4 MiB、音频文件为 64 MiB，文件下载超时为 60 秒。
9. **按实际用量结算。** 将 `usage.duration_ms` 除以 1,000 后替换预估秒数，使用成功尝试的价格快照计算实际费用，按差额结算并更新用户、渠道和消费日志。保留小数秒，不把时长折算成 Token。分轨使用已汇总的时长，不再乘以轨数。后处理时长 `usage.final_duration_ms` 不参与计费。

<a id="pricing"></a>

## 运营定价与额度预留

在渠道中声明对外模型及映射后，进入 **系统设置 → 计费与支付 → 模型定价 → 模型价格 → 计费表达式 → 可视化编辑器**，选择该对外模型，按分钟填写各档单价。每次额外加收可单独设置。

Go 提供 Seed Audio 专属 `UsageSchema`，复用原有价格矩阵、费用试算、表达式生成、保存校验和求值引擎。`audio_type` 由最终提交内容确定，`seconds` 在预扣时取该档上限，结算时取实际用量。

| 计费档位 | 由实际提交内容识别 | 预留上限 |
| --- | --- | ---: |
| `generation` | 文本生成，或参考音频、图片且无参考视频 | 360 秒 |
| `video_reference` | 含 `reference_video` 的参考生成 | 360 秒 |
| `dubbing` | 原生 `dubbing_video` 与翻配配置 | 360 秒 |
| `separation` | 原生 `separate_audio`，最多 6 条输出音轨 | 2,160 秒累计 |

用量表达式以美元求值。每档费用为「每次加收 + 秒数 × 每分钟单价 ÷ 60」，再乘分组倍率和 `QuotaPerUnit`，舍入为整数 Quota。单价和倍率以本次尝试的快照为准。

以[普通生成测试样例](#fixtures)为例，每分钟 1 USD，额外加收为 0，倍率为 1。先按 360 秒预留 6 USD。上游返回 25,080 ms 时实扣 0.418 USD，退还 5.582 USD。对账以最终 Quota 为准。

<a id="failures"></a>

## 失败处理与费用归属

| 失败位置 | 处理约定 |
| --- | --- |
| 上游请求失败或明确返回业务错误 | 交给现有错误分类与重试策略，最终失败释放未结算预留 |
| 生成成功，但网关下载文件失败 | 沿用 Replicate 的下载失败处理。按现有策略决定是否重新生成，最终失败退还预留。平台可能承担已生成产物的费用 |
| 网关已取得完整文件，写回客户端失败 | 记录交付错误，保留用量并正常结算，不再生成 |
| 生成成功但计费用量异常 | 依照 [D4](#review) 返回不可重试的 502，记录异常并释放未结算预留 |

<a id="acceptance"></a>

## 验收标准

每项均用受控上游验证。观察上游收到的请求、客户端结果、预留和实扣流水、消费日志。验收时以实际请求次数与净余额变化为准。具体样例见 [计费与响应样例](#fixtures)。

### A. 双入口与请求转换

- [x] **AC-01**　有效令牌、可用分组和授权模型能走两个入口。缺失令牌、无模型权限、触发限流的请求按现有策略拒绝，生成请求数和净扣款均为零。
- [x] **AC-02**　同一文本分别从两个入口提交，每次只发起一次同步生成。兼容入口下载一次并返回与文件一致的字节，原生入口不下载，返回完整 JSON。两者均无需 Task ID 或轮询。
- [x] **AC-03**　按[兼容请求字段表](#fields)分别验证音色、音频、图片、视频和音频配置映射。显式 `false` 和 `0` 到达方舟，缺省可选字段不会被错误补零。按 D1 验证缺省格式、音色前缀和支持格式。
- [x] **AC-04**　按 D1 验证不支持的参数。兼容入口请求分轨、翻配或流式响应，素材超限、角色冲突或缺失必要字段时，提交前返回 400，生成次数为零。传统 OpenAI TTS 不套用 Seed Audio 专属限制。
- [x] **AC-05**　原生分轨保留全部音轨、类型和说明。原生翻配使用 `dubbing_video` 并传递 `dubbing_config` 和 `include`，保留上游返回的视频、源字幕和译文字幕。翻配无文本时不套用文生音频的必填要求。

### B. 渠道与协议选择

- [x] **AC-06**　首尝试使用 Distribute 已选渠道。对外名经两级映射到 `doubao-seed-audio-1-5-261128` 后，鉴权与定价仍使用对外身份，方舟收到链尾模型名。循环映射在提交前失败。按 D5 验证别名价格。
- [x] **AC-07**　按 D3 用纯文本、音频参考、图片参考、视频参考、翻配、分轨六组输入验档。翻配与参考视频命中不同档。按最终发送内容核对档位，客户端伪造 `audio_type`、`seconds` 或覆盖参数不能降低预留。
- [x] **AC-08**　Seed Audio 使用 VolcEngine Adaptor、渠道 BaseURL 和方舟 Bearer 密钥。自定义地址不会重复拼接路径。传统 TTS 仍使用既有 OpenSpeech 分支。仅凭 `ep-…` 不启用 Seed Audio，原生入口不降级到传统 TTS。

### C. 运营定价

- [x] **AC-09**　按 D2、D3，模型 ID 和明确映射到它的别名均可在现有编辑器看到四个有效档位。可独立填写单价与每次加收，保存、刷新、重新打开后价格一致，后台与对外价格说明单位一致。
- [x] **AC-10**　用 [样例表](#fixtures) 中的时长试算，倍率为 1 时与实际结算一致。按 D2 验证 0.35/分钟、1 毫秒和 90 秒，确保单价往返不因显示精度丢失，毫秒不向上取整。
- [x] **AC-11**　未声明的用量字段、混用 Token 变量和 `u()`、非法价格或负费用无法保存或生效。按 D5 区分缺价和运营显式零价。普通同步模型仍不能执行任意任务用量表达式。

### D. 预扣、切换渠道与交付失败

- [x] **AC-12**　发起上游请求前按上限预留。普通生成、参考视频和翻配取 360 秒，分轨取 2,160 秒。付费请求钱包或受限令牌余额不足时不发起生成且无残留预留。覆盖钱包信任额度、订阅和免费分组。
- [x] **AC-13**　渠道 A 失败后，B 从原始 DTO 重新映射，A 的请求体与凭证不会泄漏给 B。用 [重试样例](#fixtures) 验证同价不重扣、涨价只补差额、补差失败不发送、降价留待结算。按 D5 验证混合映射。
- [x] **AC-14**　网关下载失败时走普通错误策略。设重试次数为 0 时只生成一次并退还预留。允许重试一次且错误可重试时，第二次成功共生成两次，客户只结算成功尝试。全部失败释放预留，不产生成功消费。
- [x] **AC-15**　已完整取得音频后模拟向客户端写入失败，记录交付异常，生成次数仍为 1，按有效时长结算一次，不触发全额退款。

### E. 最终结算、对账与回归

- [x] **AC-16**　按 D2、D3 覆盖四档数值样例。用 `duration_ms` 替换预估时长，忽略 `final_duration_ms`。多轨总时长仅计算一次。无 Audio Tokens 也收取正确时长费用。
- [x] **AC-17**　预扣后修改后台价格，本次仍按成功尝试的快照结算，下一请求应用新价。额外加收、分组倍率及 Quota 换算均只执行一次。结算后重复调用结算或退款不会再次改变净余额。
- [x] **AC-18**　按 D4 覆盖用量缺失、零、负数、小数毫秒、超限、超大整数。普通任务 360,000 ms 和分轨 2,160,000 ms 合法，各加 1 ms 越界。任何路径不得溢出为负扣款。无有效产物时不得按成功交付处理。
- [x] **AC-19**　消费日志能核对对外模型、渠道、档位、预估和实际时长、价格快照或命中规则、最终 Quota。用户及渠道统计与账务一致。结算错误可追溯，敏感凭证和签名下载链接不写入新增日志。
- [x] **AC-20**　回归传统火山 TTS、其他 OpenAI Speech、转写、翻译、普通文本和 Seedance 任务。既有路径、凭证格式、价格、重试与退款行为不变。未引入新渠道类型、插件依赖或结果恢复服务。

<a id="e2e"></a>

### F. 独立端到端验收与兼容性对照

用一条命令运行四个可独立执行的场景，每个场景从客户视角发起一次带测试令牌的 HTTP 请求。整套运行时使用同一网关实例，同时启用 Seed Audio 和常规模型的渠道与价格。按请求分别记录调用次数、余额差值和日志。任一断言失败时命令返回非零退出码。

- [x] **AC-21**　使用同一别名、同一文本及同一模拟产物，分别从 OpenAI Speech 和方舟原生入口调用 Seed Audio。每次生成一次，交付格式各自正确，预扣与实扣完全相同。

采用[普通生成样例](#fixtures)，设置可用余额充足且不跳过预扣。按以下四个观察点验收。

| 观察点 | 可验证结果 |
| --- | --- |
| OpenAI 客户端 | 向 `/v1/audio/speech` 提交 `voice-pro` 和文本，收到 200、匹配 WAV 的 Content-Type 和与测试文件逐字节一致的响应。文件服务收到 1 次 GET，无生成密钥 |
| 原生客户端 | 向 `/api/v3/contents/generations` 提交 `voice-pro` 和对应的 `content[]`，收到 200 和完整原生 JSON，保留音频 URL、字幕及用量。文件服务收到 0 次 GET |
| 模拟供应商 | 每个场景方舟生成接口收到 1 次 POST，模型已映射为 `doubao-seed-audio-1-5-261128`，文本及渠道凭证正确。返回音频 URL、字幕和两个不同的时长 |
| 账务 | 模拟方舟返回前已预留 3,600,000 Quota。按 25,080 ms 实扣 250,800，退回 3,349,200。核对用户及受限令牌净扣款、渠道统计和唯一一条成功消费日志 |

- [x] **AC-22**　普通文本模型回归。向 `/v1/chat/completions` 发送非流式 `gpt-4o-mini` 请求。仅模拟 Chat 服务收到 1 次 POST，模型、消息和渠道凭证正确。客户端收到 200、预期文本和 Token 用量。预扣、按 Token 结算及消费日志与改动前的固定基线一致。
- [x] **AC-23**　其他音频模型回归。通过与 AC-21 相同的 `/v1/audio/speech` 请求 `tts-1`，传入原有支持的 `voice: "alloy"`、`speed: 1.25` 和 PCM 格式。仅模拟 Speech 服务收到 1 次 POST，参数保持原有语义。客户端收到 200、正确的音频类型和完整字节。预扣、音频用量、净扣款和消费日志与改动前的固定基线一致。

**兼容性判据**　AC-22 和 AC-23 均不得请求方舟生成或文件服务，不能套用 Seed Audio 的参数限制、时长预扣或计费档位。各自产生一条成功消费日志，用户及受限令牌净扣款、渠道用量增量与基线一致。

**隔离要求**　在临时库写入测试用户、令牌、分组、渠道、映射和价格。真实执行路由、中间件、渠道选择、Adaptor、预扣及结算。所有供应商和文件服务均用本地 Mock，无需真实密钥或生产数据库。测试结束清理数据并关闭服务，重复执行结果一致。

<a id="fixtures"></a>

## 计费与响应样例

这些是可重放的测试输入，**不代表官方价格或生产默认配置**。为便于直接核对整数额度，使用 USD、`QuotaPerUnit = 600000`、分组倍率 1、额外加收 0，无其他倍率。表中每分钟价格由测试运营账号录入。

| 档位 | USD/分钟 | 预留秒 | 预留 Quota | 实际毫秒 | 实扣 Quota | 退回 Quota |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| generation | 1.00 | 360 | 3,600,000 | 25,080 | 250,800 | 3,349,200 |
| video_reference | 6.00 | 360 | 21,600,000 | 90,000 | 5,400,000 | 16,200,000 |
| dubbing | 4.00 | 360 | 14,400,000 | 60,000 | 2,400,000 | 12,000,000 |
| separation | 0.35 | 2,160 | 7,560,000 | 180,000 | 630,000 | 6,930,000 |

普通生成固定返回 `duration_ms = 25080`、`final_duration_ms = 24990`。分轨固定返回 3 条音轨、总计 180,000 ms。额外用普通生成 1 ms 验证实扣 10 Quota。90 秒普通生成，另加 0.10 USD/次，分组倍率 1.5 时，实扣 1,440,000 Quota。

**重试样例**　以下额度独立于上表。先预留 600，依次模拟新渠道目标预留 600、800、500，新增预留应为 0、200、0。最终实际费用 300 时退回 500，若全部失败则退回 800。另测从 600 补到 800 余额不足的分支，禁止提交该次请求，最终失败释放 600。

<a id="results"></a>

## 隔离验收记录

基线为 `main@d59561fd6`，功能分支为 `feat/seed-audio-1-5`。验收使用真实路由、中间件、渠道、账务和日志，供应商和文件下载由本地 HTTP 服务模拟。下表按验收项列出测试名称和实际结果。

| 验收项 | 测试 | 输入与观察结果 |
| --- | --- | --- |
| AC-01 | TestSeedAudioRejectBeforeSubmit、TestSeedAudioRateLimit | 双入口无令牌 401，越权 403，共享限流 429。零生成、零实扣 |
| AC-02 | TestSeedAudioE2E | 同一文本分别 POST 一次。Speech GET 一次并逐字节匹配 WAV，原生 GET 零次且保留扩展字段 |
| AC-03 | TestSeedAudioMatrix、TestSeedAudioE2E | 裸音色补前缀，已有引用顺序不变。显式零和 false 保留，未传配置保持缺省。覆盖 WAV、MP3、PCM、Ogg Opus |
| AC-04 | TestSeedAudioRejectBeforeSubmit、TestSeedAudioLegacyRoutes | 模型缺失、预设音色、speed、流式、格式、采样率、角色或数量不合规均在生成前返回 400。传统 TTS 仍可使用 alloy 和 speed |
| AC-05 | TestSeedAudioMatrix | 三轨及描述完整。无文本翻配保留视频、词表、源字幕和译文字幕 |
| AC-06 | TestSeedAudioE2E、TestSeedAudioRejectBeforeSubmit、TestSeedAudioFunding | 对外名 voice-pro 经 voice-internal 映射到正式 ID。别名价与正式 ID 价分别为 1 和 2 USD/分钟，按 1 结算。循环和缺价均零提交 |
| AC-07 | TestSeedAudioMatrix、TestSeedAudioRejectBeforeSubmit | 文本、音频、图片、视频、翻配、分轨六组输入按实际内容分档。伪造用量无效，覆盖导致降档时返回 400 |
| AC-08 | TestSeedAudioDelivery、TestSeedAudioLegacyRoutes、TestPath2RelayMode | 自定义根地址、带 /api/v3 的地址及完整路径均只拼接一次。方舟使用独立 Bearer，ep- 前缀仍走传统凭证格式，原生拒绝降级 |
| AC-09 | TestSeedAudioPricing、save-errors.test.tsx、dynamic-price.test.ts | 正式 ID 和别名均有四档。旧倍率保留在配置中且不生效。新价保存、重开和公开价格卡均为 0.35/分钟，混合映射显示冲突 |
| AC-10 | task-expr.test.ts、task-pricing-copy.test.tsx、TestSeedAudioMatrix | 两次生成表达式完全相同，四档试算与[计费样例](#fixtures)一致。1 ms 收 10，25.08 秒显示 0.418 USD |
| AC-11 | TestSeedAudioPricing、TestSeedAudioFunding | 拒绝未知字段、非法枚举、负价、混用 Token、纯 Token 和旧倍率。缺价拒绝，显式零价允许。普通同步路径拒绝用量表达式 |
| AC-12 | TestSeedAudioMatrix、TestSeedAudioFunding、TestSeedAudioReservation | 在上游响应前查实 360 或 2,160 秒预留。信任额度不跳过，钱包和令牌少 1 均零提交。订阅预留 3,600,000，结算 900,000。免费组可切付费组 |
| AC-13 | TestSeedAudioDelivery、TestSeedAudioReservation | 两个独立上游实测参数、凭证、映射隔离。目标 600 → 600 → 800 → 500 时实际持有 600 → 600 → 800 → 800，成功退 500，失败退 800。涨价后实扣 501,600，补款不足或跨计量时 B 零提交 |
| AC-14 | TestSeedAudioDelivery | 下载失败无重试时一次生成，允许一次重试时两次生成。全部失败零实扣，第二次成功只收 250,800。覆盖超时、空文件、过大文件、错误类型和异常 JSON |
| AC-15 | TestSeedAudioDelivery/client_write_failure | 写入失败仅生成一次，实扣 250,800，管理员日志含 delivery_failed |
| AC-16 | TestSeedAudioMatrix、TestSeedAudioE2E | 按原始毫秒计费，忽略后处理时长。四档依次实扣 250,800、5,400,000、2,400,000、630,000，三轨未重复计价 |
| AC-17 | TestSeedAudioFunding/frozen_price、TestSeedAudioReservation | 90 秒加 0.10 USD 并乘 1.5 后收 1,440,000，下一请求按新价收 2,700,000。重复结算和退款净额不变 |
| AC-18 | TestSeedAudioBoundaries、TestSeedAudioMatrix、TestSeedAudioFunding | 两个上限均可用。各超 1 ms、缺失、零、负数、小数、超大整数、空产物或意外多轨均返回 502，零下载、零实扣、无重试。渠道状态码覆盖不能改写该错误。预扣饱和零提交并留审计 |
| AC-19 | TestSeedAudioSettlementAudit、TestSeedAudioE2E、detail-preview.test.tsx | 正常账务与用户、令牌、渠道、消费日志一致。结算回滚保留预扣 600，丢失回执记录 300 和 commit_unknown。日志可核对时长、档位、表达式及换算基数，不含测试密钥或签名 URL |
| AC-20 | TestSeedAudioLegacyRoutes、TestBuiltInPluginRoutesAreServedBesideHostRoutes、TestDoubaoNativeOfficialBodies、TestDoubaoSeedanceUsageFacts、TestTaskAdaptorChainsDoubaoThroughNewAPIUpstream | 传统火山 TTS 实扣 15，转写和翻译各 60。普通文本、Speech 及 Seedance 提交、查询和计量回归通过 |
| AC-21 | TestSeedAudioE2E/SeedAudioSpeech、SeedAudioNative | 两次分别预留 3,600,000、实扣 250,800、退回 3,349,200。两条独立消费记录 |
| AC-22 | TestSeedAudioE2E/ChatRegression | 改动前后均只调用 Chat 一次，输入 1,000、输出 2,000 Token，预留 27，实扣 15,000 |
| AC-23 | TestSeedAudioE2E/SpeechRegression | 改动前后均只调用 Speech 一次，PCM 48,000 字节，输入 5、输出 17 Token，预留 15，实扣 219 |
