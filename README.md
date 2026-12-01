# CPA Model Tester

CLIProxyAPI 插件：在管理面板中直接选择指定凭证与模型发起测试，支持流式与非流式响应检测、首字延迟（TTFT）与总耗时统计、Token 用量及完整响应/错误查看。

## 订阅安装（第三方插件源）

1. 确认 CLIProxyAPI 为支持插件的 CGO 构建版本，并在管理面板开启 **启用插件系统**。
2. 在 **第三方插件源** 中添加以下 Registry URL 并保存：

```text
https://raw.githubusercontent.com/Wu2200/cpa-plugin-model-tester/main/registry.json
```

3. 在插件商店中找到 **Model Tester（模型测试）** 点击安装并启用。
4. 在侧边栏插件菜单中打开 **Model Tester** 即可使用。

## 单独下载

可在 [Releases](https://github.com/Wu2200/cpa-plugin-model-tester/releases) 页面下载对应系统与架构的压缩包。
