# 工程约定

更新日期：2026-12-09。

遵循 [StuHelper 根仓工程约定](https://github.com/StuHelper/stuhelper/blob/develop/AGENTS.md)。本模块维护课程、教师、学院、开课学期、教师官网站点与个人选课记录，独占 `catalog` PostgreSQL 18 schema。

## 职责与技术约束

- 代码按 `httpapi/ → 根包 Service → postgres/` 单向调用；数据访问采用 `pgx/v5` + `sqlc`（动态筛选条件使用 `squirrel`）和统一迁移工具，禁止拼接 SQL 字符串或自行编写迁移解析器。
- 公开目录接口仅返回当前学校准入范围内的课程与教师，个人课表与选课记录按登录账号隔离；平台起始学期（默认 2023 秋）等参数通过后台配置中心管理，不在源码中写死。
- 常规目录与详情读接口在实时鉴权后返回 `Cache-Control: private, no-cache` 和基于 `revision` 的强 `ETag`（命中返回 `304`），配合 `singleflight` 与 `expirable LRU` 防击穿。
- 修改接口时先改 `contracts/catalog.openapi.json`，执行 `make generate` 生成 `oapi-codegen v2` Strict Server 代码并同步更新 `@stuhelper/sdk`。

## 本地验证

- 正式构建与检查设置 `GOWORK=off`；使用合成教务数据与独立运行/迁移账号运行 `make setup && bash scripts/check-with-postgres.sh`，并在 [module.yaml](module.yaml) 的 `scenario_tests` 登记真实测试函数名。
