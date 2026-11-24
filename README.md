# 光序校园助手后端

面向西安建筑科技大学，查询下一场个人考试和公开校园百科。服务按请求处理对话和教务数据。

## 本地联调

在本目录用 Air 启动热重载。首次运行时，Go 会下载 Makefile 指定的 Air 版本。Air 启动时会读取可选的 `.env`，修改环境变量后重启 Air。

~~~sh
make dev
~~~

也可以用 `make run` 或 `go run .` 直接启动。`make build` 将可执行文件写入 `bin/xauat_data_ai`。`make test`、`make test-race` 和 `make vet` 分别运行测试、竞态检测和静态检查。`make clean` 清理本地二进制和 Air 产物。

服务默认在 `127.0.0.1:8080` 运行样例模式，无需密钥。以下命令分别查询样例考试和校园卡补办资料。

~~~sh
curl -fsS http://127.0.0.1:8080/healthz

curl -sSN http://127.0.0.1:8080/v1/chat \
  -H 'Content-Type: application/json' \
  -H 'X-Edu-Session: sample-session' \
  -d '{"message":"我下一场考试是什么时候"}'

curl -sSN http://127.0.0.1:8080/v1/chat \
  -H 'Content-Type: application/json' \
  -d '{"message":"校园卡丢了怎么补办"}'

curl -sSN http://127.0.0.1:8080/v1/chat \
  -H 'Content-Type: application/json' \
  -d '{"message":"需要去哪里呢","context":{"wikiTopic":"校园卡"}}'
~~~

把样例考试的会话改为 `sample-expired`、`sample-empty` 或 `sample-error`，可分别试跑失效会话、无待考和上游失败。询问「校园停车怎么办理」可以试跑百科无结果。样例百科的链接可打开本地样例文章，办理内容均为合成数据。样例考试日期随北京时间变化。

## Flutter 联调接口

`POST /v1/chat` 接收 UTF-8 JSON。`message` 必填，最多 1,000 个字符。`context.wikiTopic` 可选，最多 64 个字符，来源为前一条回复的 `done.wikiTopic`，只用于补全百科追问。请求体上限 8 KiB。公开百科请求省略教务会话头。

校验通过后返回 HTTP 200 和 `text/event-stream`。每个事件的数据行都是一个 JSON 对象，按表格中的顺序发送。

| 事件 | 字段 |
| --- | --- |
| `text` | `text` 是完整的回复。 |
| `component` | 可选。包含 `version`、`type`、`data`。 |
| `done` | `code` 表示任务结果，`wikiTopic` 随适用的百科回复返回。 |

联调组件 `version` 为 `1`。`exam_card` 的 `data` 包含 `name`、`time`、`location`。`wiki_source_card` 的 `data` 包含 `title`、`summary`、`url`。Flutter 遇到未知版本或组件时可以直接展示同一回复的 `text`。组件到 A2UI 的映射待 Flutter GenUI 兼容验证后固定。

可用 [考试 SSE 样例](examples/next-exam.sse) 和 [百科 SSE 样例](examples/wiki-source.sse) 验证解析器。

| `done.code` | 含义 |
| --- | --- |
| `ok` | 已返回考试或百科来源。 |
| `login_required` | 进入光序现有教务登录流程。 |
| `no_upcoming_exam` | 教务返回的安排中没有尚未开始的考试。 |
| `exam_unavailable` | 考试数据暂时无法获取、解析或验证。 |
| `exam_disabled` | 个人查询或当前登录类型尚未开启。 |
| `wiki_not_found` | 未找到可回答问题的已发布文章。 |
| `wiki_unavailable` | 百科查询或摘要生成失败。 |
| `unsupported` | 问题超出首版范围。 |
| `model_unavailable` | 意图识别失败或模型返回无效结果。 |
| `timeout` | 本次对话超时。 |

HTTP 校验错误返回 `{"code":"…"}`。400 表示 `invalid_request`、`invalid_session_header` 或 `secure_transport_required`，405 表示 `method_not_allowed`，413 表示 `request_too_large`，415 表示 `unsupported_media_type`，429 表示 `busy`。429 包含 `Retry-After`。断流时，客户端可以展示已收到的文字，并根据是否收到 `done` 判断本次回复是否完整。

## 真实上游配置

环境变量由运行环境注入。真实模式使用 HTTPS 调用上游。模型端点需兼容 OpenAI Chat Completions 的 JSON 对象响应格式。

| 变量 | 默认值或用途 |
| --- | --- |
| `APP_MODE` | `sample` 或 `live`，默认 `sample`。 |
| `LISTEN_ADDR` | `127.0.0.1:8080`。 |
| `CHAT_TIMEOUT` | 上游对话总时限，默认 `20s`。 |
| `CHAT_MAX_CONCURRENT` | 对话并发上限，默认 `16`。 |
| `MODEL_BASE_URL` | 真实模式必填，如 `https://api.openai.com/v1`。服务自动拼接 `/chat/completions`。 |
| `MODEL_API_KEY`、`MODEL_NAME` | 真实模式必填。 |
| `LUMINOUS_MCP_URL` | `https://luminous.xauat.site/mcp`。 |
| `LUMINOUS_MCP_TOKEN` | Luminous 启用服务端 Bearer 校验时配置。 |
| `WIKI_MCP_URL` | `https://baike.xauat.site/api/mcp`。 |
| `WIKI_MCP_TOKEN` | 真实模式必填。 |
| `WIKI_ORIGIN` | 百科原文链接站点，默认 `https://baike.xauat.site`。 |
| `TLS_CERT_FILE`、`TLS_KEY_FILE` | 成对配置。启用真实考试时必填。 |
| `EXAM_VERIFIED_LOGIN_MODES` | 默认空。通过账号隔离验证后，可设为 `0`（本科）、`1`（研究生）或 `0,1`。 |

配置密钥和模型后，用 `APP_MODE=live go run .` 启动真实百科联调。通过校园卡补办题检查摘要与原文是否一致、原文链接能否打开。若该主题没有已发布文章，使用已有校园办事文章及对应问题完成验收。

### 真实考试开启条件

服务目前通过 `X-Edu-Session` 接收单次请求的教务 Cookie，通过 `X-Edu-Login-Mode` 检查客户端声明的登录类型是否已开启。登录类型头用于开放范围控制，用户身份由教务上游通过 Cookie 绑定。Go 只把 `school_code=XAUAT` 和 `cookie` 传给 Luminous 考试工具。启用时需要让 HTTPS 连接到达 Go 服务，反代可透传 TLS 或重新建立 TLS 连接。反代访问日志应排除教务会话头和请求体。

- 针对拟开启的登录类型，用两个获授权账号分别查询。确认省略学号时，每个 Cookie 只能返回对应本人记录。
- 用过期 Cookie、无待考账号和正常有待考账号验证三条结果，并将科目、开始时间、地点与光序教务页核对。Luminous 工具返回教务 HTTP 401 或 403 时映射为 `login_required`。MCP 自身鉴权失败归入 `exam_unavailable`。
- Luminous 现有工具不会转发 `x-loginMode`。如果 Cookie 单独不足以定位用户、登录类型或失效状态，保持对应登录类型关闭，并先补齐上游的身份绑定或认证错误契约。

## Docker 打包

在支持 BuildKit 的 Docker 环境中运行 `make package` 或 `./build.sh`，默认构建 `xauat-data-ai:local`。容器内监听 8080，下面的示例将端口发布到宿主机的回环地址。

~~~sh
make package
docker run --rm -p 127.0.0.1:8080:8080 xauat-data-ai:local
~~~

容器启动后，在另一个终端检查服务。

~~~sh
curl -fsS http://127.0.0.1:8080/healthz
~~~

可用 `IMAGE` 指定镜像名和标签，`PLATFORM` 指定目标平台，`ARCHIVE` 将镜像额外导出为 tar 文件。打包只构建本地镜像和可选归档。

~~~sh
IMAGE=xauat-data-ai:v0.1.0 PLATFORM=linux/amd64 ARCHIVE=dist/xauat-data-ai-linux-amd64.tar ./build.sh
docker load -i dist/xauat-data-ai-linux-amd64.tar
~~~

真实模式通过 `docker run --env-file` 注入配置。启用服务端 TLS 时，将证书和私钥只读挂载到容器，设置容器内的 `TLS_CERT_FILE` 和 `TLS_KEY_FILE`，并确保运行用户 `65532` 可读取它们。

## 验证

~~~sh
go test ./...
go test -race ./...
go vet ./...
~~~
