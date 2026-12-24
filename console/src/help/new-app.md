---
title: 接一个新应用
summary: 网关上一条命令接上后端，然后在 Fabric 里点“发布应用”。
keywords: 新应用 后端 app.json install.sh 发布应用 入口
group: 发布与应用
---
## 谁做什么

1. 在 Gatekeeper 里建好这个应用的受众和要用的客户端。
2. 网关负责人写一个 `app.json`：应用在哪个网络和地址、受众、开放给 Fabric 的路径前缀和方法。
3. 先看会改什么：`install.sh <site.env> app look app.json`。不通过就按它列的改，这一步什么都不动。
4. 再做：`install.sh <site.env> app apply app.json`。中途出错它自己退回原样。
5. 应用负责人在 API Fabric 里点“发布应用”，放进应用生成的 OpenAPI 文件，看变化后发布。

## 要知道的

- 加新应用时网关会断一下（不到一秒），`look` 会事先说明。
- 第 5 步做完之前，新应用的地址一律不通。
- 控制台里不能加应用：控制台没有改服务器的权限。发布好之后，在 [接口](#/routes) 能看到它。
