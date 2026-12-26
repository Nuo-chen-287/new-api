# Seed Audio 1.5 上线运营配置 SOP

适用于已部署 Seed Audio 兼容功能的 New API 站点。本文依据 2026-12-26 的本地配置和验收记录整理，对应提交 `44288d732`。配置保存在站点数据库中，发布代码不会把本地渠道、价格和令牌带到服务器。

**完成标准**　客户用同一个短模型名，能从原生入口拿到音频链接，从 OpenAI Speech 入口拿到可播放的 WAV。模型广场展示四档分钟价，使用日志按实际时长扣费。

[建渠道](#channel) · [配价格](#price) · [建令牌](#key) · [双入口验收](#smoke) · [对账](#check) · [分轨与翻配等扩展验收](#advanced) · [排错与回退](#recovery)

## 开始前

1. 确认前端和后端均包含上述版本的功能。站点反向代理需将 `POST /api/v3/contents/generations` 和 `POST /v1/audio/speech` 都交给 New API 后端。
2. 准备可编辑渠道连接信息和模型定价的管理员账号。修改现有渠道前，记录原有模型列表、映射、分组、启用状态和价格，便于恢复。
3. 从供应商后台取得服务根地址和 API Key，确认它支持方舟原生音频生成接口及完整模型 ID。两个下游入口都依赖该上游接口。
4. 确认测试账号所在分组。本次用 `default`、生效倍率 1。线上如果已有客户使用该组，可先在受控测试组验收，再开放目标组。

| 要用的值 | 填在哪里 |
| --- | --- |
| 供应商地址和供应商 Key | 仅填入渠道。下文以 `https://supplier.example.com` 为占位地址 |
| 自己的 New API 站点地址和站内 API 密钥 | 仅用于客户端请求。测试命令中换成自己的站点域名和令牌 |
| 对外短名 `doubao-seed-audio-1-5` | 渠道模型列表、映射左侧、模型定价、令牌模型限制和客户端请求 |
| 上游完整 ID `doubao-seed-audio-1-5-261128` | 模型映射右侧。本版网关靠这个完整 ID 识别 Seed Audio |

<a id="channel"></a>

## 1. 创建火山方舟渠道

进入 **渠道 → 创建渠道**。有现成渠道时，可进入 **编辑渠道** 并保留其他模型的原有配置。

### 1.1 连接与模型

1. 选择内置渠道 **火山方舟（VolcEngine，#45）**。本次渠道名称为「火山方舟」，名称可按供应商区分。
2. 使用第三方供应商时，在 **API 基础 URL** 这行的**标签文字上连续点击 10 次**。看到「已解锁豆包自定义 API 地址编辑」后，区域下拉框会变成输入框。关闭编辑窗口后再次修改需重新解锁。
3. 用供应商根地址替换预填的 `https://ark.cn-beijing.volces.com`。例如填写 `https://supplier.example.com`，网关会请求 `https://supplier.example.com/api/v3/contents/generations`。根地址后不要加 `/v1` 或 `/tasks`。
4. 在 **API 密钥** 中填写供应商的原始 Key。网关自动添加 `Bearer` 前缀，无需填写传统 TTS 的组合凭证。
5. 在 **模型** 中手动加入 `doubao-seed-audio-1-5` 并选定目标分组。供应商拉取列表里没有短名时也可以手动添加。

### 1.2 路由与映射

进入 **路由与映射 → 模型映射 → JSON**。新渠道可直接粘贴下方对象。已有映射时只合并其中一项，保留其他键值。

```json
{
  "doubao-seed-audio-1-5": "doubao-seed-audio-1-5-261128"
}
```

1. 核对「请求模型名称」是短名，「上游模型名称」是完整 ID。即使供应商能直接接受短名，也要保留这条映射。
2. 核对模型列表仍包含短名。本次只对外提供短名，未额外开放完整 ID。不要把同一短名同时指向传统 TTS。
3. 保存渠道并确认已启用。本次优先级、权重均为 0，未设置请求头覆盖、参数覆盖或自动同步上游模型。已有多渠道路由时沿用站点策略。
4. 重新打开渠道，检查第三方域名、分组和映射均已保存。新渠道的编号由本站分配，无需复刻本地编号。

**检查点**　本次没有单独创建模型元数据，也没有安装任务插件。渠道启用后，在模型定价中搜索短名即可。渠道页的通用连通性测试可能调用聊天接口，音频可用性以第 4 节的实际请求为准。

<a id="price"></a>

## 2. 为对外短名设置售价

**先核对币种。** 进入 **系统设置 → 计费与支付 → 货币与展示**。本地为 USD 展示，人民币兑美元汇率采用后端默认值 7.3，1 USD 对应 500,000 Quota。该汇率不会实时更新。已有站点应保留自己的汇率、充值价格和额度设置。

进入 **系统设置 → 计费与支付 → 模型定价 → 模型价格**。搜索 `doubao-seed-audio-1-5`，选中该行，选择 **计费表达式**。下列两种录价方式任选一种。

### 方式 A · 直接粘贴本次验收表达式

适用于沿用本次美元售价的站点。选择 **编辑器模式 → 表达式编辑器**，完整替换该模型的原表达式。

```text
u("audio_type") == "generation"
  ? tier("generation", u("seconds") * 0.136986301370 / 60)
  : u("audio_type") == "video_reference"
  ? tier("video_reference", u("seconds") * 0.821917808219 / 60)
  : u("audio_type") == "dubbing"
  ? tier("dubbing", u("seconds") * 0.547945205479 / 60)
  : tier("separation", u("seconds") * 0.047945205479 / 60)
```

原始表达式始终使用美元。以上单价已按 **人民币分钟价 ÷ 7.3** 换算，公式末尾的 `/ 60` 用于将秒数折算为分钟。系统汇率变化不会重写已保存的表达式。若要维持固定人民币售价，请按新汇率重新录价。

### 方式 B · 用可视化编辑器录入四档单价

选择 **编辑器模式 → 可视化编辑器**。先看「定价货币」和表头单位，再按对应币种填一列。每次额外加收填 0。

| 音频任务 | 计费档位 | 本次人民币目标价 / 分钟 | 本次 USD / 分钟 | 预留上限 |
| --- | --- | ---: | ---: | ---: |
| 文本、音频或图片参考生成 | `generation` | 1.00 | 0.136986301370 | 360 秒 |
| 视频参考，含音视频联合参考 | `video_reference` | 6.00 | 0.821917808219 | 360 秒 |
| 视频翻配 | `dubbing` | 4.00 | 0.547945205479 | 360 秒 |
| 音频分轨 | `separation` | 0.35 | 0.047945205479 | 2,160 秒总计 |

- 站点已启用人民币展示时，可选 **站点货币（CNY）**，直接填写人民币列。可视化编辑器会按站点汇率换算为美元。
- 选择 **USD** 时按美元录入。若目标是人民币价且站点汇率不同，先换算单价，再填写结果。直接填 `1` 会按每分钟 1 美元计费。
- 表中是本次验收采用的售价。正式运营时按已批准的售价执行，供应商实际成本另行核对。

### 保存后复核

1. 点击 **保存模型价格**，刷新后重新打开短名，核对四档、单价、分钟单位和额外加收。
2. 打开 **模型广场**，搜索短名，展开价格详情。按本次配置和倍率 1，USD 范围约为 **$0.047945–$0.821918/分钟**，切换全站人民币展示后为 **¥0.35–¥6/分钟**。无需为了此模型修改全站显示模式。
3. 检查没有遗留零价测试式 `tier("base", u("seconds") * 0 / 60)`，也没有使用普通 Token 价格。零价会让本站免费提供服务，供应商仍可能收费。

<a id="key"></a>

## 3. 创建站内验收令牌

1. 使用测试账号进入 **API 密钥 → 创建 API 密钥**，选择与渠道相同且该账号可用的分组。本次明确选择 `default`。
2. 如果启用 **模型限制**，允许 `doubao-seed-audio-1-5`。核对密钥已启用且未过期。
3. 检查钱包和受限令牌的可用额度能覆盖单次预扣。按上表和倍率 1，普通生成、视频参考、翻配、分轨单次最多分别预留约 ¥6、¥36、¥24、¥12.60。连续测试还要留出前面请求的实际消费。
4. 复制完整站内令牌，保留 `sk-` 前缀。仅在下方终端提示时输入，勿将密钥或返回的签名链接写入文档。

<a id="smoke"></a>

## 4. 从客户入口验证两种协议

用 macOS 或 Linux 的 Bash、zsh 执行。将第一行改成**自己的 New API 站点根地址**，不要带末尾斜杠或 `/v1`。整个验收在同一个终端进行，每条成功请求都会独立计费。

```bash
SEED_SITE='https://api.example.com'
printf 'New API Key > ' && read -rs SEED_KEY && printf '\n'
```

### 4.1 原生协议 · 查 JSON 和用量

```bash
curl -sS --max-time 600 "$SEED_SITE/api/v3/contents/generations" \
  -H "Authorization: Bearer $SEED_KEY" \
  -H 'Content-Type: application/json' \
  --data-raw '{
    "model": "doubao-seed-audio-1-5",
    "content": [{"type":"text","text":"请用普通话说：你好，今天的声音测试开始了。"}],
    "output_format": "wav"
  }' \
  -w '\nHTTP %{http_code}\n'
```

**通过**　HTTP 200，能打开 `content.audios[0].url` 并听到台词，`usage.duration_ms` 为正数。记录本次时长用于对账。响应中的模型可能显示带日期的上游 ID。

### 4.2 OpenAI Speech · 查实际音频文件

```bash
SEED_DIR=$(mktemp -d "${TMPDIR:-/tmp}/seed-audio.XXXXXXXX") &&
curl -sS --max-time 600 "$SEED_SITE/v1/audio/speech" \
  -H "Authorization: Bearer $SEED_KEY" \
  -H 'Content-Type: application/json' \
  --data-raw '{
    "model": "doubao-seed-audio-1-5",
    "input": "请用普通话说：你好，今天的声音测试开始了。",
    "response_format": "wav"
  }' \
  -o "$SEED_DIR/speech.wav" \
  -w 'HTTP %{http_code}  %{content_type}\n响应文件保存在 %{filename_effective}\n'
```

**通过**　HTTP 200，响应类型为 WAV 音频，文件能播放。若返回非 200 或 JSON，按文本查看响应文件中的错误。不要传 `voice: "alloy"`、`speed` 或流式参数。两次生成的时长可能不同，分别按各自用量核对。

<a id="check"></a>

## 5. 核对日志和实际扣款

进入 **使用日志**，按短模型名、测试令牌和请求时间筛选。每次成功调用应有一条对应的消费记录。核对渠道、分组、档位及实扣金额。若页面未展示原始毫秒数，用原生响应中的 `usage.duration_ms` 对账。

**复算方法**

1. 计费秒数 = `usage.duration_ms` ÷ 1,000。保留小数秒，忽略后处理时长 `final_duration_ms`。分轨用量已汇总，不再乘轨数。
2. 实扣 Quota = 四舍五入［（计费秒数 × 美元分钟价 ÷ 60 + 每次加收）× 生效分组倍率 × `QuotaPerUnit`］。
3. 实扣美元 = 实扣 Quota ÷ `QuotaPerUnit`。下表使用本次站点的 500,000 和倍率 1，时长取自实际响应。新请求按自身时长复算。

| 本地原生接口实测 | 计费毫秒 | 实扣 Quota | 实扣 USD |
| --- | ---: | ---: | ---: |
| 普通生成 | 9,040 | 10,320 | 0.020640 |
| 视频参考 | 30,080 | 206,027 | 0.412054 |
| 音频分轨 | 54,000 | 21,575 | 0.043150 |
| 视频翻配 | 18,080 | 82,557 | 0.165114 |

以第一笔为例，先按 360 秒预扣 410,959 Quota，结算后退回 400,639，最终扣 10,320。该笔 `final_duration_ms` 为 8,598，未参与计费。

本地共查到 10 条原生成功记录，其中第一条为零价测试。OpenAI Speech 已通过模拟上游验收，部署后仍需完成第 4.2 节的真实文件下载测试。

<a id="advanced"></a>

## 6. 扩展验收 · 多模态、分轨和翻配

以下示例使用[方舟音频教程](https://console.volcengine.com/ark/region%3Acn-beijing/docs/seed-audio-1-5)和[方舟人像示例](https://docs.volcengine.com/docs/ark/seedance-portrait-asset-guide?lang=zh)中的公开测试素材。链接失效时，换成自己有权使用、供应商可直接访问的文件地址。

在第 4 节的同一终端定义以下函数。单独执行这段只做准备，后面按需逐条调用。

```bash
seed_audio_native() {
  curl -sS --max-time 600 "$SEED_SITE/api/v3/contents/generations" \
    -H "Authorization: Bearer $SEED_KEY" \
    -H 'Content-Type: application/json' \
    --data-binary @- -w '\nHTTP %{http_code}\n'
}
```

### 6.1 单素材参考

每个代码块只提交一次。前两项命中 `generation`，第三项命中 `video_reference`。图片不能和参考音频、视频放进同一请求。

**音频参考**　试听新台词是否沿用参考说话人的音色。

```bash
seed_audio_native <<'JSON'
{"model":"doubao-seed-audio-1-5","content":[
  {"type":"text","text":"用 @音频1 的音色说：早上好，今天我们去公园散步吧。"},
  {"type":"audio_url","role":"reference_audio","audio_url":{"url":"https://asset.ark-doc-resources.cn/files/audio-generation/seed-audio-1-5-tav2a-reference-audio.wav"}}
],"output_format":"wav"}
JSON
```

**图片参考**　试听人物与音色是否相配。

```bash
seed_audio_native <<'JSON'
{"model":"doubao-seed-audio-1-5","content":[
  {"type":"text","text":"为 @图片1 中的人物匹配合适的声音，说：大家好，很高兴在这里见到你。"},
  {"type":"image_url","role":"reference_image","image_url":{"url":"https://asset.ark-doc-resources.cn/images/video-generation/r2v_edit_pic1.jpg"}}
],"output_format":"wav"}
JSON
```

**视频参考**　播放返回的合成视频，与下一节的指定音色版本对比。

```bash
seed_audio_native <<'JSON'
{"model":"doubao-seed-audio-1-5","content":[
  {"type":"text","text":"配合画面节奏，用普通话说：有些回忆，就藏在时间里。"},
  {"type":"video_url","role":"reference_video","video_url":{"url":"https://asset.ark-doc-resources.cn/videos/audio-generation/seed-audio-1-5-tav2a-reference-video.mp4"}}
],"output_format":"wav","include":["video_url"]}
JSON
```

### 6.2 音频和视频联合参考

```bash
seed_audio_native <<'JSON'
{
  "model":"doubao-seed-audio-1-5",
  "content":[
    {"type":"text","text":"用 @音频1 的音色，配合画面节奏说：有些回忆，就藏在时间里。"},
    {"type":"audio_url","role":"reference_audio","audio_url":{"url":"https://asset.ark-doc-resources.cn/files/audio-generation/seed-audio-1-5-tav2a-reference-audio.wav"}},
    {"type":"video_url","role":"reference_video","video_url":{"url":"https://asset.ark-doc-resources.cn/videos/audio-generation/seed-audio-1-5-tav2a-reference-video.mp4"}}
  ],
  "output_format":"wav",
  "include":["video_url"]
}
JSON
```

**通过**　听到指定台词，声音与参考音色接近，合成视频的声音与画面节奏匹配。日志命中 `video_reference`。

### 6.3 音频分轨

```bash
seed_audio_native <<'JSON'
{
  "model":"doubao-seed-audio-1-5",
  "content":[
    {"type":"text","text":"请把全部说话声单独分成一轨，其余背景声音合成另一轨。"},
    {"type":"audio_url","role":"separate_audio","audio_url":{"url":"https://asset.ark-doc-resources.cn/audio/audio-generation/seed-audio-1-5-separate-zh-ac47febb38b0-input.wav"}}
  ],
  "output_format":"wav"
}
JSON
```

**通过**　检查 `content.audios[]` 中每条音轨的 `type`、`description` 和 `url`，分别试听人声和背景声。日志命中 `separation`。

### 6.4 视频翻配（英语转中文）

```bash
seed_audio_native <<'JSON'
{
  "model":"doubao-seed-audio-1-5",
  "content":[
    {"type":"video_url","role":"dubbing_video","video_url":{"url":"https://asset.ark-doc-resources.cn/videos/audio-generation/seed-audio-1-5-dubbing-input-en.mp4"}}
  ],
  "dubbing_config":{"target_language":"zh"},
  "output_format":"wav",
  "include":["video_url","subtitles.srt","subtitles_source.srt"]
}
JSON
```

**通过**　打开 `content.video_url` 的 MP4，核对中文配音和口型节奏。`content.audios[0].url` 是独立配音，`content.subtitles[0].url` 是中文字幕，`content.subtitles_source[0].url` 是英文原字幕。可将 SRT 拖入 IINA 或 VLC 查看。日志命中 `dubbing`。

分轨和翻配仅支持原生入口。OpenAI Speech 的 `audio_urls` 和 `video_url` 用于参考生成，不能替代上述两种任务。验收完成后执行 `unset SEED_KEY`，按需停用临时令牌。

<a id="recovery"></a>

## 7. 排错与回退

| 现象 | 优先检查 |
| --- | --- |
| 第三方地址只能选择官方区域 | 确认选中了火山方舟 #45，账号可编辑敏感设置，在「API 基础 URL」标签文字上点击 10 次 |
| 401、403 或找不到可用渠道 | 核对站内令牌、短名授权、分组、渠道启用状态及预扣余额。若日志显示上游拒绝，再检查渠道内的供应商 Key |
| 404、返回网页或走到传统 TTS | 核对反向代理是否保留完整路径、供应商地址是否多了 `/v1`、短名是否映射到带日期的完整 ID |
| 400，提示渠道不兼容、时长价格缺失或无效 | 在渠道和定价页逐字比对短名，检查映射方向、同名渠道冲突和四档表达式。只给完整 ID 定价不能覆盖短名 |
| 价格为 0 或相差约 7.3 倍 | 检查是否仍是零价、分组倍率是否为 0、是否把人民币数字填进了 USD 表达式 |
| 原生成功但 Speech 下载失败 | 从服务器排查音频链接的网络可达性、有效期、下载策略及文件类型。下载限制为 60 秒、64 MiB。避免连续重试造成上游重复生成 |
| 502，提示计费时长无效 | 要求供应商返回有效的原始 `usage.duration_ms`。核查本次预扣已释放，保存脱敏请求编号用于排查 |

**暂停与回退**　新建的专用渠道可先停用。共用渠道只移除本次新增的短名路由，避免影响其他模型。待在途请求结算后，按变更前记录恢复模型列表、映射、分组和价格。保留消费记录，核对钱包与令牌净扣款。

## 上线签收

- [ ] 目标分组的渠道已启用，短名映射和四档价格在刷新后仍正确。
- [ ] 原生 JSON 和 OpenAI WAV 均已在部署站点真实调用并试听。
- [ ] 视频参考、分轨和翻配的产物及计费档位已核对。
- [ ] 已核对至少一笔实际扣款和预扣差额，未遗留零价或测试令牌权限。
- [ ] 已记录验收日期、站点、版本、渠道名、分组及脱敏请求编号。
