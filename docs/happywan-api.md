# HappyWan 视频生成 API（下游接入）

模型 ID：`happywan`。这是异步接口：**提交一次 → 保存返回的 id → 查询任务 → 下载成片**。提交成功不代表生成成功。

## 1. 准备调用

使用服务方分配的网关地址和 API 令牌。地址不含末尾斜杠或 `/v1`，令牌不含 `Bearer ` 前缀。以下示例适用于 Bash，需安装 curl。

```bash
export BASE_URL='https://gateway.example.com'
export API_KEY='替换为你的网关令牌'
```

- 提交：`POST /v1/videos`，请求体为 JSON。查询：`GET /v1/videos/{id}`。两次请求使用同一令牌。
- 示例中的 `media.example.com` 是占位域名，请替换为服务端可直接下载的素材地址，确保签名不过期。无需配置上游密钥或异步请求头。
- 下面每段 POST 都会创建独立任务，可能产生费用。只运行所需的示例，勿把整篇文档当作脚本执行。

## 2. 选择输入方式

| 需求 | input.media 中的 type | parameters.reference_task_type |
|---|---|---|
| 文本生成 | 不传 | auto |
| 固定首帧、尾帧或两者 | first_frame、last_frame | auto |
| 参考图片、视频、音频 | reference_image、reference_video、reference_audio 可混合 | reference |
| 编辑已有视频 | 至少一个 reference_video | edit |
| 延长已有视频 | 只能有 reference_video | extend |

**音频的两个开关不是一回事：** `parameters.audio` 决定成片是否有音轨；`input.media` 中的 `reference_audio` 提供声音参考。仅设 `audio: true` 不会导入外部音频。首尾帧与所有参考素材互斥，不能固定首帧同时传参考音频。若必须保留原始音轨，可先生成无声视频，再在后期合成原音频。

## 3. 完整请求示例

### 3.1 文生视频

不提供素材。audio 为 true 时由模型生成声音。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "海浪漫过沙滩，镜头沿海岸线平移，能听到海浪和海鸥声。"
  },
  "parameters": {
    "reference_task_type": "auto",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": true
  }
}
JSON
```

### 3.2 图生视频：指定首帧

图片严格作为第一帧，不只是风格参考。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "从图中构图开始，镜头缓慢推近，花瓣随微风摆动。",
    "media": [
      {
        "type": "first_frame",
        "url": "https://media.example.com/first_frame-1.jpg"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "auto",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": true
  }
}
JSON
```

### 3.3 图生视频：指定尾帧

仅指定最后一帧。本例关闭声音。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "镜头从远处的花园缓慢推进，最后停在指定画面。",
    "media": [
      {
        "type": "last_frame",
        "url": "https://media.example.com/last_frame-1.jpg"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "auto",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": false
  }
}
JSON
```

### 3.4 图生视频：首尾帧过渡

首帧和尾帧各一张。return_last_frame 请求返回成片的最后一帧图片，和输入 last_frame 不是同一参数。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "镜头固定，花苞逐渐绽放，自然过渡到尾帧。",
    "media": [
      {
        "type": "first_frame",
        "url": "https://media.example.com/first_frame-1.jpg"
      },
      {
        "type": "last_frame",
        "url": "https://media.example.com/last_frame-1.jpg"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "auto",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": true,
    "return_last_frame": true
  }
}
JSON
```

### 3.5 参考生视频：多张图片

参考图用来指导内容，不锁定具体帧。图1、图2 按 reference_image 出现顺序编号。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "将图1的白色小船放在图2的湖面上，保持小船外形，镜头从侧面跟拍。",
    "media": [
      {
        "type": "reference_image",
        "url": "https://media.example.com/reference_image-1.jpg"
      },
      {
        "type": "reference_image",
        "url": "https://media.example.com/reference_image-2.jpg"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "reference",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": true
  }
}
JSON
```

### 3.6 参考生视频：视频动作与图片外观

各类素材分别编号。视频排在数组首位，后面的图片仍然叫图1。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "参考视频1的镜头运动，展示图1中的小船，保持船身颜色不变。",
    "media": [
      {
        "type": "reference_video",
        "url": "https://media.example.com/reference_video-1.mp4"
      },
      {
        "type": "reference_image",
        "url": "https://media.example.com/reference_image-1.jpg"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "reference",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": true
  }
}
JSON
```

### 3.7 参考生视频：图片加指定音频

想用自己的音频，传 reference_audio。图片需用 reference_image，不能用 first_frame。音频是生成参考，不保证逐采样复制原声。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "以图1的海岸为场景，参考音频1的鼓点切换远景和近景，保留海浪氛围。",
    "media": [
      {
        "type": "reference_image",
        "url": "https://media.example.com/reference_image-1.jpg"
      },
      {
        "type": "reference_audio",
        "url": "https://media.example.com/reference_audio-1.mp3"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "reference",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": true
  }
}
JSON
```

### 3.8 参考生视频：仅音频

没有图片或视频时，也能用一段音频引导画面。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "根据音频1的节奏生成夜空烟花，重拍时烟花绽放。",
    "media": [
      {
        "type": "reference_audio",
        "url": "https://media.example.com/reference_audio-1.mp3"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "reference",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": true
  }
}
JSON
```

### 3.9 全能参考：图片、视频、音频一起用

用提示词明确每份素材的作用。此例输出竖屏 MOV，并请求尾帧。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "使用图1的灯塔外观，运镜参考视频1，镜头推进的速度跟随音频1的节奏。",
    "media": [
      {
        "type": "reference_image",
        "url": "https://media.example.com/reference_image-1.jpg"
      },
      {
        "type": "reference_video",
        "url": "https://media.example.com/reference_video-1.mp4"
      },
      {
        "type": "reference_audio",
        "url": "https://media.example.com/reference_audio-1.mp3"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "reference",
    "resolution": "720P",
    "ratio": "9:16",
    "duration": 5,
    "audio": true,
    "output_format": "mov",
    "return_last_frame": true
  }
}
JSON
```

### 3.10 视频编辑

必须包含参考视频，保持自适应比例和智能时长。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "将视频1改为水彩画风格，保留原来的运动轨迹和镜头构图。",
    "media": [
      {
        "type": "reference_video",
        "url": "https://media.example.com/reference_video-1.mp4"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "edit",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": -1,
    "audio": true
  }
}
JSON
```

### 3.11 视频延长

仅允许 reference_video。单向延长返回新增片段，不含原片；双向延长返回完整片段，duration 表示总时长。

```bash
curl -sS -X POST "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "happywan",
  "input": {
    "prompt": "将视频1向后延长5秒，镜头沿原方向前进，保持光照和动作连续。",
    "media": [
      {
        "type": "reference_video",
        "url": "https://media.example.com/reference_video-1.mp4"
      }
    ]
  },
  "parameters": {
    "reference_task_type": "extend",
    "resolution": "720P",
    "ratio": "adaptive",
    "duration": 5,
    "audio": true
  }
}
JSON
```

## 4. 获取任务 ID、查询与下载

提交成功响应示例（字段值仅作演示）：

```json
{"id":"task_example","task_id":"task_example","object":"video","model":"happywan","status":"queued","progress":0,"created_at":1797401000}
```

保存 `id`。建议每 15 秒查询一次，直到成功或失败。网络超时不等于任务失败，已有 ID 时不要重复提交。

```bash
TASK_ID='task_example'  # 替换为提交响应的 id
curl -sS "$BASE_URL/v1/videos/$TASK_ID" \
  -H "Authorization: Bearer $API_KEY"
```

| status | 下一步 |
|---|---|
| queued / in_progress | 排队中或生成中，继续查询 |
| completed | 读取 metadata.url，尽快下载 |
| failed | 停止轮询，检查 error.code 和 error.message（若有） |
| unknown 或其他未识别值 | 不要视为成功，限制重试次数，保留任务 ID 联系服务方 |

成功响应示例（已请求尾帧）：

```json
{
  "id": "task_example",
  "object": "video",
  "model": "happywan",
  "status": "completed",
  "progress": 100,
  "created_at": 1797401000,
  "completed_at": 1797401120,
  "metadata": {
    "url": "https://media.example.com/result.mp4",
    "last_frame_url": "https://media.example.com/last.jpg",
    "output_format": "mp4",
    "usage": {"duration": 5.0, "input_video_duration": 0.0, "output_video_duration": 5.0, "fps": 24, "ratio": "16:9", "video_count": 1, "SR": 720}
  }
}
```

`metadata.last_frame_url`、`output_format`、`usage` 按实际结果返回。时长单位为秒，可带小数。`usage.duration` 是输入视频与输出视频的合计时长，成片长度看 `output_video_duration`。不要用合计时长代替成片时长或直接推算账单。

结果链接通常有效 24 小时，请及时转存。下载时保留完整签名参数，**不要向素材或成片地址发送网关令牌**。

```bash
VIDEO_URL='替换为 metadata.url 的完整值'
curl -fL "$VIDEO_URL" -o result.mp4  # MOV 输出改用 result.mov
```

失败响应示例（节选）：

```json
{"id":"task_example","status":"failed","error":{"code":"InvalidParameter","message":"Invalid input media."}}
```

## 5. 参数速查

`model` 必填，值为 `happywan`。`input.prompt` 和 `input.media` 至少提供一项。提示词建议不超过 25,000 个字符。每个素材对象都必须有 `type` 和 `url`。以下字段放在 `parameters` 内，省略时由模型使用默认值。

| 字段 | 类型 | 默认值 | 可选值与限制 |
|---|---|---|---|
| reference_task_type | 字符串 | auto | auto、reference、edit、extend |
| resolution | 字符串 | 1080P | 480P、720P、1080P，注意大写 P |
| ratio | 字符串 | adaptive | adaptive、21:9、16:9、4:3、1:1、3:4、9:16；编辑和延长只用 adaptive |
| duration | 整数 | -1 | -1 表示智能时长，或 2～45 秒；编辑只用 -1 |
| audio | 布尔值 | true | false 表示不输出音轨，不是字符串 |
| return_last_frame | 布尔值 | false | true 时请求返回 JPEG 尾帧 |
| output_format | 字符串 | mp4 | mp4、mov |
| watermark | 布尔值 | false | 是否添加水印 |

### 素材要求

| 素材 | 数量及大小 | 格式与时长 |
|---|---|---|
| 首帧、尾帧 | 各最多 1 张，单张 ≤30 MB | 建议 JPG、PNG、WebP，单边 240～8000 像素 |
| 参考图片 | 最多 50 张，单张 ≤30 MB | 同上；图片宽高比不超过 8:1 |
| 参考视频 | 最多 10 段，单段 ≤200 MB | MP4/MOV，24～60 fps，单段 2～45 秒，视频合计 ≤45 秒 |
| 参考音频 | 最多 10 段，单段 ≤15 MB | WAV/MP3，单段 2～45 秒，音频合计 ≤45 秒 |

推荐使用公网 HTTPS 直链。图片、音频也可用完整 Data URL，例如 `data:audio/mp3;base64,<完整编码>`，不要只传裸 Base64。视频请用链接。网关还可能限制请求体大小。

### 常见错误

- **提交返回 400**：检查 JSON 类型和字段层级，特别是时长、首尾帧与参考素材混用、编辑和延长的参数。未拿到任务 ID 时不要开始轮询。
- **鉴权或模型权限错误**：确认令牌有效，且已开通 happywan。不要把令牌贴进工单。
- **素材读取失败**：确认链接直接返回文件而非网页、不要求登录，且格式、时长和大小符合限制。
- **查询不到任务**：检查是否使用提交时的网关、令牌和返回的公开 id。遇到限流或临时服务错误时，延长查询间隔。

模型参数与素材限制参考：[HappyWan 官方 API 文档](https://docs.bailian.console.aliyun.com/zh/model-studio/happywan-video-generation-api-reference)。请求地址、鉴权和响应结构以本文的网关接口为准。
