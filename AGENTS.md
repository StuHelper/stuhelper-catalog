# 工程约定

更新日期：2026-12-09。

遵循 [StuHelper 根仓工程约定](https://github.com/StuHelper/stuhelper/blob/develop/AGENTS.md)。本模块维护课程、教师、学院、开课学期、教师官网站点与选课记录事实，独占 `catalog` PostgreSQL 18 schema。

## 专属边界与约束

- 代码按 `httpapi/ → 模块根包 Service → postgres/` 单向分层；数据访问采用 `pgx/v5` + `sqlc`（动态筛选按需用 `squirrel`）与工作区标准迁移工具，严禁字符串拼接 SQL 或手写迁移解析器。
- 公开目录接口仅返回当前学校准入允许的课程与教师，本人课表与选课引用按认证主体严格隔离；开课截止学期（如默认 2023 秋）等参数须通过动态策略配置中心管理，严禁源码硬编码。
- 常规目录与详情读接口在实时鉴权后返回 `Cache-Control: private, no-cache` 与基于 `revision` 的强 `ETag`，配合 `singleflight` + `expirable LRU` 防击穿。
- 改接口先改 `contracts/catalog.openapi.json`，执行 `make generate` 生成 `oapi-codegen v2` Strict Server 代码并同步 `@stuhelper/sdk`。

## 本地验证

- 正式构建与检查设置 `GOWORK=off`；使用合成教务数据和独立运行/迁移身份运行 `make setup && bash scripts/check-with-postgres.sh`，并在 [module.yaml](module.yaml) 的 `scenario_tests` 登记真实测试函数名。
