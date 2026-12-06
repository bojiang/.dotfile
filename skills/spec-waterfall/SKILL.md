---
name: spec-waterfall
description: 以 NLTest 为核心的瀑布流开发流程：从 Stakeholder 视角对齐需求 → NLTest CRUD（复杂状态机按需调用 Allium 做形式化保证）→ 独立实现与验证收敛。
---

# Spec Waterfall

以 **NLTest** 为唯一真理来源的轻量开发流程。所有需求演进与系统维护都收敛到 Stakeholder 视角的 NLTest；仅当某条期望涉及复杂状态机时，将 **Allium** 作为该 NLTest 下的形式化验证工具。

## 流程

1. **Stage 0 — 需求对齐（Stakeholder 视角）**
   - 将 PRD、讨论或现有代码抬升到具体的 **Stakeholder**（终端用户、维护者、运维等），理清因果链：`Stakeholder → Interest → Expectation → Result`。
   - **主体检查**：`Result` 必须是该 Stakeholder 能直接感知和判断的结果；不把某角色无法判断的内部细节强行算作它的期望。

2. **Stage 1 — NLTest CRUD（按需使用 Allium）**
   - 对项目 NLTest 做全局增删改查（新增、更新、拆分、删除），冲突点先向人确认。
   - **复杂状态机按需用 Allium**：日常功能不写 `.allium`。仅当某项期望依赖复杂状态机（多状态流转、超时/并发转换等）时，在对应的 NLTest 中声明“状态机安全/完整性靠形式化建模保证”，并用 Allium 建模 + `scripts/analyse_spec.py` 检查死锁、不可达状态和死转换。

3. **Stage 2 — 独立实现与验证**
   - **独立推导**：实现依据 NLTest（及附带的状态模型），不看具体测试体；验证（NLTest 评审、单测/E2E、`analyse_spec.py`）依据 NLTest 期望独立编写或执行，不抄实现。

4. **Stage 3 — 验证收敛**
   - 运行验证直到所有相关期望通过。失败时先定位原因：
     - **实现缺失**：修实现；同一问题修补 2 次仍不收敛，放弃补丁，按 NLTest 重写该模块。
     - **验证偏差**：按 NLTest 原意重写验证逻辑。
     - **期望或模型矛盾**：回到 Stage 1 更新 NLTest（及 Allium 模型）后重新推导。
