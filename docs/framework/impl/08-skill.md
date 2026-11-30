# 游戏技能、战斗与空间：实现与维护

这里的技能（Skill）指游戏里的火球、治疗、召唤这类技能。框架把技能定义编译成执行计划（`Program`），由运行时（`Runtime`）推进；游戏世界通过 `Host` 接口提供读属性、选目标、结算伤害这些实际能力。

第一次接入先读[设计与使用](../guide/08-skill.md)。这一篇写给要改框架代码的人：先看契约和修改检查，需要找代码时再展开源码索引。

## 1. 实现范围

本篇覆盖三个包：

- `gameplay/skill`：技能的解析、编译、运行时，以及子包 `combat`、`combatcomponent`、`skillcompose`、`skillsync` 和示例。
- `gameplay/attribute`：属性定义与容器。
- `infra/base/spatial`：网格地形、分块索引和寻路。

## 2. 契约

改代码时下面几条不能破坏：

1. 技能 `Runtime` 不在 Nest 的回滚域里，战斗 DAO 的修改随 DAO 事务回滚。两者的回滚域保持分开。
2. Spawn 与 Summon 的生命周期不同，不要混用。
3. Host 声明的能力表要和它真实支持的能力一致，可以用 `CheckHostCapabilities` 核对。`RecordingHost` 这类包装器要真的转发并记录可选调用，不能只转发能力表。
4. 表现事件按顺序下发。对客户端的隐私过滤由 `skillsync` 的 projector 负责。
5. `RuntimeCheckpoint` 只接受当前版本（`RuntimeCheckpointVersion`）。旧版本恢复时返回 `ErrCheckpointUnsupported`。

## 3. 修改并发、失败与恢复逻辑

动手前，沿正式调用入口确认四件事：谁拥有这份状态，锁和事务的作用域，在哪里准入，在哪里释放。

一次请求可能落在这几种结果里：明确拒绝、已经接纳、结果未知、持久确认、投影完成。每一种都要有对应的错误和收尾责任。

改了公开类型、配置或线格式，要同时更新生成器、调用方和[设计与使用](../guide/08-skill.md)。这样同一个 tag 的实现和文档只有一套契约。

写测试时：

- 修并发问题，用可控的 barrier 或时钟先构造出修前的失败。不要靠 sleep 碰运气让测试通过。
- 停机测试要检查在途回调和依赖是否释放。
- 持久化测试要检查恢复后的数据，以及重复输入的处理。
- 外部系统的真实故障单独测试。

## 4. 源码索引

表里的“—”表示这个文件没有导出类型，只有函数、方法或内部实现。

<details>
<summary>展开源码文件与导出类型</summary>

### attribute

| 源码 | 导出类型 |
| --- | --- |
| [attribute.go](../../../gameplay/attribute/attribute.go) | `AttrID`、`AttrValue`、`Meta`、`Profile` |
| [container.go](../../../gameplay/attribute/container.go) | `Selector`、`Snapshot`、`Container` |

### skill

| 源码 | 导出类型 |
| --- | --- |
| [canonical_definition.go](../../../gameplay/skill/canonical_definition.go) | — |
| [compile.go](../../../gameplay/skill/compile.go) | — |
| [compile_ability.go](../../../gameplay/skill/compile_ability.go) | `AbilityPropertyHandle`、`AbilityReadPlan` |
| [compile_authority.go](../../../gameplay/skill/compile_authority.go) | `AuthorityIdentity`、`AuthorityProvider` |
| [compile_budget.go](../../../gameplay/skill/compile_budget.go) | — |
| [compile_capability.go](../../../gameplay/skill/compile_capability.go) | — |
| [compile_context.go](../../../gameplay/skill/compile_context.go) | `InputLayout`、`PhaseGraph`、`RandomSite`、`ComputedLimits`、`AttributeReadPlan`、`FilterPlan`、`ProcPlan` |
| [compile_effect_result.go](../../../gameplay/skill/compile_effect_result.go) | — |
| [compile_environment.go](../../../gameplay/skill/compile_environment.go) | `AttributeHandle`、`ResourceHandle`、`StatusHandle`、`UnitTemplateHandle`、`CollisionLayerHandle`、`DamageTypeHandle`、`ElementHandle`、`GameplayTagHandle`、`SharedStateHandle`、`TemporalProfileHandle`、`AttributeCatalog`、`AttributeCatalogEntry`、`ResourceCatalog`、`ResourceCatalogEntry`、`StatusCatalog`、`StatusCatalogEntry`、`StatusAttributeModifier`、`UnitTemplateCatalog`、`UnitTemplateCatalogEntry`、`UnitTemplateAttributeOverridePolicy`、`UnitTemplateParameterPolicy`、`CollisionLayerCatalog`、`CollisionLayerCatalogEntry`、`DamageTypeCatalog`、`DamageTypeCatalogEntry`、`ElementCatalog`、`ElementCatalogEntry`、`GameplayTagClass`、`GameplayTagCatalog`、`GameplayTagCatalogEntry`、`CombatPolicyCatalog`、`SharedStateCatalog`、`SharedStateCatalogEntry`、`AbilityControlCatalog`、`AbilityPropertyPolicy`、`TemporalSnapshotCatalog`、`TemporalSnapshotProfile`、`GameplayCatalog`、`MotionCapabilityCatalog`、`MotionSpawnTrajectoryPair`、`MotionVariantCapability`、`SpawnPropertyCatalog`、`SpawnPropertyHandle`、`SpawnPropertySlotBinding`、`SpawnPropertyPolicy`、`VisualCatalog`、`VisualLimits`、`VisualElementDescriptor`、`VisualCategoryDescriptor`、`VisualThemeDescriptor`、`NumericAuthority`、`CompileLimits`、`CompileEnvironment` |
| [compile_graph.go](../../../gameplay/skill/compile_graph.go) | — |
| [compile_host_capability.go](../../../gameplay/skill/compile_host_capability.go) | — |
| [compile_identity.go](../../../gameplay/skill/compile_identity.go) | — |
| [compile_input.go](../../../gameplay/skill/compile_input.go) | — |
| [compile_lifetime.go](../../../gameplay/skill/compile_lifetime.go) | — |
| [compile_memory.go](../../../gameplay/skill/compile_memory.go) | — |
| [compile_motion.go](../../../gameplay/skill/compile_motion.go) | — |
| [compile_normalize.go](../../../gameplay/skill/compile_normalize.go) | — |
| [compile_optional.go](../../../gameplay/skill/compile_optional.go) | — |
| [compile_owned_entity.go](../../../gameplay/skill/compile_owned_entity.go) | — |
| [compile_proc.go](../../../gameplay/skill/compile_proc.go) | — |
| [compile_quantity.go](../../../gameplay/skill/compile_quantity.go) | — |
| [compile_random.go](../../../gameplay/skill/compile_random.go) | — |
| [compile_shape.go](../../../gameplay/skill/compile_shape.go) | — |
| [compile_snapshot.go](../../../gameplay/skill/compile_snapshot.go) | — |
| [compile_state.go](../../../gameplay/skill/compile_state.go) | — |
| [compile_status.go](../../../gameplay/skill/compile_status.go) | — |
| [compile_tags.go](../../../gameplay/skill/compile_tags.go) | — |
| [compile_temporal.go](../../../gameplay/skill/compile_temporal.go) | — |
| [compile_typecheck.go](../../../gameplay/skill/compile_typecheck.go) | — |
| [compile_visual.go](../../../gameplay/skill/compile_visual.go) | — |
| [diagnostic.go](../../../gameplay/skill/diagnostic.go) | `DiagnosticSeverity`、`Severity`、`DiagnosticCode`、`Diagnostic` |
| [doc.go](../../../gameplay/skill/doc.go) | — |
| [environment_kinds.go](../../../gameplay/skill/environment_kinds.go) | — |
| [eval_contexts.go](../../../gameplay/skill/eval_contexts.go) | — |
| [executor.go](../../../gameplay/skill/executor.go) | — |
| [fixed_math.go](../../../gameplay/skill/fixed_math.go) | — |
| [generated.go](../../../gameplay/skill/generated.go) | `GeneratedResult`、`Rejection`、`RejectionError` |
| [host.go](../../../gameplay/skill/host.go) | `Host`、`HostEventCompactor`、`InputPositionResolver`、`InputPositionRequest`、`AbilityRelationProvider`、`ReadRequest`、`ReadPayload`、`ResourceRead`、`PositionRead`、`AttributeRead`、`ReadResult`、`SelectRequest`、`SelectResult`、`SelectShape`、`SingleSelectShape`、`CircleSelectShape`、`RingSelectShape`、`ConeSelectShape`、`LineSelectShape`、`RectangleSelectShape`、`RaycastSelectShape`、`ChainSelectShape`、`PathSelectShape`、`NearestValidSelectShape`、`SelectFilter`、`AliveSelectFilter`、`NotCasterSelectFilter`、`RelationSelectFilter`、`StatusSelectFilter`、`AttributeSelectFilter`、`VisibleSelectFilter`、`TargetableSelectFilter`、`LineOfSightSelectFilter`、`GameplayTagSelectFilter`、`SelectOrderBy`、`SelectDirection`、`SelectOrder` |
| [host_capability.go](../../../gameplay/skill/host_capability.go) | `HostCapabilityCatalog`、`HostCapabilityTable`、`HostCapabilityProvider`、`HostCapabilityKind`、`HostCapability` |
| [host_capability_check.go](../../../gameplay/skill/host_capability_check.go) | `HostCapabilityProbe` |
| [host_combat.go](../../../gameplay/skill/host_combat.go) | `DamageCommand`、`DamageResult`、`DamageEffectResult`、`HealCommand`、`HealResult`、`HealEffectResult`、`ShieldCommand`、`ShieldResult`、`ShieldEffectResult`、`StatusCommand`、`RemoveStatusCommand`、`DispelStatusCommand`、`StatusResult`、`StatusEffectResult`、`AttributeModifierCommand`、`AttributeModifierResult`、`AttributeModifierEffectResult` |
| [host_command.go](../../../gameplay/skill/host_command.go) | `EffectCommand`、`EffectCommandPayload`、`TeleportCommand`、`KnockbackCommand`、`PullCommand`、`ResourceCommand`、`SummonCommand`、`SummonAttributeOverride`、`SummonParameterBinding`、`EffectResult`、`ExpectedFailureReason`、`ResultOutcome`、`TeleportEffectResult`、`SummonEffectResult`、`StateChangeEffectResult`、`AbilityChangeEffectResult`、`EntityCommandEffectResult`、`SnapshotCaptureEffectResult`、`SnapshotRestoreEffectResult`、`EffectResultPayload`、`CostEntry`、`CostPayment` |
| [host_event.go](../../../gameplay/skill/host_event.go) | — |
| [host_owned_entity.go](../../../gameplay/skill/host_owned_entity.go) | `OwnedEntityMetadata`、`OwnedEntityCommand`、`OwnedEntitiesSelectShape`、`OwnedSourceSkillFilter`、`OwnedSourceCastFilter`、`OwnedUnitTemplateFilter`、`OwnedEntityTagFilter`、`OwnedSummonTickFilter`、`OwnedSummonPreview`、`OwnedSummonTransactionID`、`OwnedEntityRuntimeHost` |
| [host_revision.go](../../../gameplay/skill/host_revision.go) | `WorldRevision`、`EventCursor`、`SpawnID`、`QueryMeta`、`QueryResultMeta`、`CommandMeta`、`CommitReceipt`、`RuntimeEvent` |
| [host_spawn.go](../../../gameplay/skill/host_spawn.go) | `SpawnCommandMeta`、`MotionStep`、`StaticMotionStep`、`FrameMotionStep`、`SteeringMotionStep`、`TrajectoryMotionStep`、`OffsetsMotionStep`、`CollisionMotionStep`、`CarryMotionStep`、`CompletionMotionStep`、`SignalsMotionStep`、`SpawnNumericSnapshot`、`SpawnStepCommand`、`SpawnStopCommand`、`SpawnHostState`、`SpawnStepResult` |
| [host_state.go](../../../gameplay/skill/host_state.go) | `StateSlot`、`StateHandle`、`StateScope`、`StateScopeBinding`、`StateReadRequest`、`StateReadResult`、`StateMutationCommand`、`StateMutationResult`、`StateChangeEvent`、`StateStore` |
| [host_status.go](../../../gameplay/skill/host_status.go) | `StatusInstanceID`、`StatusInstanceRef`、`StatusSetSelectShape`、`StatusIDSelectFilter`、`StatusTextSelectFilter`、`StatusFlagSelectFilter`、`StatusEntitySelectFilter`、`StatusSourceSkillSelectFilter`、`StatusCompareSelectFilter`、`ModifyStatusInstanceCommand` |
| [host_temporal.go](../../../gameplay/skill/host_temporal.go) | `TemporalCaptureCommand`、`TemporalRestoreCommand` |
| [host_value.go](../../../gameplay/skill/host_value.go) | — |
| [inspect.go](../../../gameplay/skill/inspect.go) | — |
| [ir.go](../../../gameplay/skill/ir.go) | — |
| [ir_ability.go](../../../gameplay/skill/ir_ability.go) | — |
| [ir_combat.go](../../../gameplay/skill/ir_combat.go) | — |
| [ir_effect.go](../../../gameplay/skill/ir_effect.go) | — |
| [ir_effect_result.go](../../../gameplay/skill/ir_effect_result.go) | — |
| [ir_event.go](../../../gameplay/skill/ir_event.go) | `EventID`、`CastID`、`EventContext` |
| [ir_flow.go](../../../gameplay/skill/ir_flow.go) | — |
| [ir_input.go](../../../gameplay/skill/ir_input.go) | — |
| [ir_motion.go](../../../gameplay/skill/ir_motion.go) | — |
| [ir_numeric.go](../../../gameplay/skill/ir_numeric.go) | — |
| [ir_owned_entity.go](../../../gameplay/skill/ir_owned_entity.go) | — |
| [ir_select.go](../../../gameplay/skill/ir_select.go) | — |
| [ir_state.go](../../../gameplay/skill/ir_state.go) | — |
| [ir_status.go](../../../gameplay/skill/ir_status.go) | — |
| [ir_temporal.go](../../../gameplay/skill/ir_temporal.go) | — |
| [ir_visit.go](../../../gameplay/skill/ir_visit.go) | — |
| [lower.go](../../../gameplay/skill/lower.go) | — |
| [memory_host.go](../../../gameplay/skill/memory_host.go) | `MemoryEntity`、`MemoryHost`、`MemoryHostOptions` |
| [memory_host_combat.go](../../../gameplay/skill/memory_host_combat.go) | — |
| [memory_host_effect.go](../../../gameplay/skill/memory_host_effect.go) | — |
| [memory_host_motion.go](../../../gameplay/skill/memory_host_motion.go) | — |
| [memory_host_owned_entity.go](../../../gameplay/skill/memory_host_owned_entity.go) | — |
| [memory_host_select.go](../../../gameplay/skill/memory_host_select.go) | — |
| [memory_host_spawn.go](../../../gameplay/skill/memory_host_spawn.go) | — |
| [memory_host_state.go](../../../gameplay/skill/memory_host_state.go) | — |
| [memory_host_status.go](../../../gameplay/skill/memory_host_status.go) | — |
| [memory_host_temporal.go](../../../gameplay/skill/memory_host_temporal.go) | — |
| [parse.go](../../../gameplay/skill/parse.go) | `ParseLimits` |
| [parse_duplicate.go](../../../gameplay/skill/parse_duplicate.go) | — |
| [phase_events.go](../../../gameplay/skill/phase_events.go) | — |
| [presentation.go](../../../gameplay/skill/presentation.go) | `PresentationEventKind`、`PresentationAnchor`、`PresentationMount`、`PresentationPlan`、`PresentationEvent`、`PresentationBatch` |
| [presentation_asset_cache.go](../../../gameplay/skill/presentation_asset_cache.go) | `VisualCatalogTrust`、`TrustedVisualCatalogs`、`VisualAssetLoader`、`VisualPlanCacheOptions`、`VisualPlanCache`、`VisualPlanLease` |
| [presentation_assets.go](../../../gameplay/skill/presentation_assets.go) | `VisualAsset`、`VisualAssetResolver`、`ResolvedVisualAsset`、`ResolvedPresentationPlan` |
| [presentation_recovery.go](../../../gameplay/skill/presentation_recovery.go) | `ActivePresentationKind`、`ActivePresentation`、`PresentationRecoverySnapshot` |
| [program.go](../../../gameplay/skill/program.go) | `Program`、`ProgramView`、`CastWindowView`、`CostView`、`MemorySlotView`、`LocalSlotView`、`PhaseView`、`RootView`、`OperationView`、`MetricSnapshot`、`StateLayoutView` |
| [program_ability.go](../../../gameplay/skill/program_ability.go) | — |
| [program_combat.go](../../../gameplay/skill/program_combat.go) | — |
| [program_digest.go](../../../gameplay/skill/program_digest.go) | — |
| [program_event.go](../../../gameplay/skill/program_event.go) | — |
| [program_effect_result.go](../../../gameplay/skill/program_effect_result.go) | `ResultFieldHandle` |
| [program_identity.go](../../../gameplay/skill/program_identity.go) | `MemoryIndex`、`LocalIndex`、`PhaseIndex`、`RootIndex`、`SelectorIndex`、`OperationIndex`、`EffectIndex`、`SpawnTemplateIndex`、`VisualIndex`、`RandomSiteIndex`、`ProgramIdentityView` |
| [program_input.go](../../../gameplay/skill/program_input.go) | `InputPort`、`InputSlotView`、`InputProgramView`、`InputLayoutView` |
| [program_operation.go](../../../gameplay/skill/program_operation.go) | — |
| [program_owned_entity.go](../../../gameplay/skill/program_owned_entity.go) | — |
| [program_quantity.go](../../../gameplay/skill/program_quantity.go) | `QuantityView` |
| [program_random.go](../../../gameplay/skill/program_random.go) | `RandomSiteView` |
| [program_select.go](../../../gameplay/skill/program_select.go) | `SelectionView`、`EffectResultView` |
| [program_spawn.go](../../../gameplay/skill/program_spawn.go) | — |
| [program_state.go](../../../gameplay/skill/program_state.go) | `PersistentStateView` |
| [program_status.go](../../../gameplay/skill/program_status.go) | — |
| [program_temporal.go](../../../gameplay/skill/program_temporal.go) | — |
| [program_visual.go](../../../gameplay/skill/program_visual.go) | `VisualView`、`SkillVisualManifest` |
| [quantity.go](../../../gameplay/skill/quantity.go) | — |
| [replay.go](../../../gameplay/skill/replay.go) | `HostRecord`、`RecordingHost`、`ReplayHost` |
| [replay_optional.go](../../../gameplay/skill/replay_optional.go) | — |
| [runtime.go](../../../gameplay/skill/runtime.go) | `RuntimeOptions`、`CastInput`、`InputPayload`、`CastStatus`、`CastWindowStage`、`CastSnapshot`、`Runtime` |
| [runtime_ability.go](../../../gameplay/skill/runtime_ability.go) | `AbilityRegistration`、`AbilityChangeResult`、`AbilityChangeEvent` |
| [runtime_cast.go](../../../gameplay/skill/runtime_cast.go) | — |
| [runtime_cast_policy.go](../../../gameplay/skill/runtime_cast_policy.go) | — |
| [runtime_cast_window.go](../../../gameplay/skill/runtime_cast_window.go) | — |
| [runtime_checkpoint.go](../../../gameplay/skill/runtime_checkpoint.go) | `RuntimeCheckpoint`、`ProgramResolver`、`ProgramResolverFunc` |
| [runtime_dispatch.go](../../../gameplay/skill/runtime_dispatch.go) | — |
| [runtime_effect_result.go](../../../gameplay/skill/runtime_effect_result.go) | `EffectResultEvent` |
| [runtime_eval.go](../../../gameplay/skill/runtime_eval.go) | — |
| [runtime_event.go](../../../gameplay/skill/runtime_event.go) | — |
| [runtime_host_capability.go](../../../gameplay/skill/runtime_host_capability.go) | — |
| [runtime_input.go](../../../gameplay/skill/runtime_input.go) | — |
| [runtime_mutation.go](../../../gameplay/skill/runtime_mutation.go) | `StateMutationKind`、`StateMutation`、`StateMutationBatch` |
| [runtime_owned_entity.go](../../../gameplay/skill/runtime_owned_entity.go) | — |
| [runtime_proc.go](../../../gameplay/skill/runtime_proc.go) | `PassiveActivationID`、`AbilityHandle`、`PassiveCandidate`、`PassiveRouter` |
| [runtime_random.go](../../../gameplay/skill/runtime_random.go) | — |
| [runtime_retention.go](../../../gameplay/skill/runtime_retention.go) | `RuntimeRetentionStats` |
| [runtime_select.go](../../../gameplay/skill/runtime_select.go) | — |
| [runtime_spawn_stop.go](../../../gameplay/skill/runtime_spawn_stop.go) | — |
| [runtime_state.go](../../../gameplay/skill/runtime_state.go) | — |
| [runtime_sync.go](../../../gameplay/skill/runtime_sync.go) | `StateEvent`、`StateEventBatch`、`CastStateSnapshot`、`CooldownStateSnapshot`、`SkillResourceSnapshot`、`AbilityOverlaySnapshot`、`AbilityStateSnapshot`、`NumericPropertySnapshot`、`SpawnStateSnapshot`、`ActivePolicySnapshot`、`PersistentStateSnapshot`、`RuntimeStateExtensionProvider`、`RuntimeStateSnapshot` |
| [runtime_temporal.go](../../../gameplay/skill/runtime_temporal.go) | — |
| [runtime_turn.go](../../../gameplay/skill/runtime_turn.go) | — |
| [runtime_value.go](../../../gameplay/skill/runtime_value.go) | `EntityID`、`SnapshotToken`、`Position`、`Direction`、`Hit`、`AbilityRef`、`RuntimeValue`、`Selection`、`SelectionQueryMeta` |
| [runtime_value_json.go](../../../gameplay/skill/runtime_value_json.go) | — |
| [runtime_value_redaction.go](../../../gameplay/skill/runtime_value_redaction.go) | `RuntimeValueRedactionOptions` |
| [scheduler.go](../../../gameplay/skill/scheduler.go) | `FrameID` |
| [spawn.go](../../../gameplay/skill/spawn.go) | `SpawnStatus`、`SpawnScope`、`StopCause`、`MotionSpawnStage`、`MotionState`、`SpawnNumericState`、`SpawnInstance`、`SpawnSignalKind`、`SpawnSignal` |
| [spawn_area.go](../../../gameplay/skill/spawn_area.go) | `AreaMemberState` |
| [spawn_motion.go](../../../gameplay/skill/spawn_motion.go) | — |
| [spawn_numeric.go](../../../gameplay/skill/spawn_numeric.go) | — |
| [spawn_owned.go](../../../gameplay/skill/spawn_owned.go) | `OwnedSpawnSnapshot` |
| [spawn_table.go](../../../gameplay/skill/spawn_table.go) | — |
| [stepper.go](../../../gameplay/skill/stepper.go) | `Driver`、`Stepper`、`StepperConfig`、`StepperStats`。`NewStepper` 构造与驱动无关的 Runtime 推进器，契约见[时间与定时器的实现篇](10-time.md)的“技能与 Buff 的推进与驱动”一节 |
| [tick_clock.go](../../../gameplay/skill/tick_clock.go) | `TickClock`，负责时刻与技能 tick 的换算；参数不合法时返回 `ErrTickClockInvalid` |
| [trace.go](../../../gameplay/skill/trace.go) | `TraceSink`、`TraceLimits`、`TraceEvent`、`TraceEventKind` |
| [value.go](../../../gameplay/skill/value.go) | `Value`、`ValueDefinition`、`NullValueDefinition`、`IntValueDefinition`、`BoolValueDefinition`、`StringValueDefinition`、`ReferenceValueDefinition`、`ExpressionValueDefinition`、`AttributeReadValueDefinition`、`StateReadValueDefinition`、`AbilityStateReadValueDefinition` |
| [value_optional.go](../../../gameplay/skill/value_optional.go) | — |
| [wire_activation.go](../../../gameplay/skill/wire_activation.go) | `ActivationDefinition`、`ActiveActivationDefinition`、`PassiveActivationDefinition`、`EventFilterDefinition`、`ProcPolicyDefinition`、`CastPolicyDefinition`、`TapPolicyDefinition`、`TogglePolicyDefinition`、`ChargePolicyDefinition`、`AmmoPolicyDefinition`、`HoldPolicyDefinition` |
| [wire_cast_window.go](../../../gameplay/skill/wire_cast_window.go) | `CastWindowDefinition` |
| [wire_combat.go](../../../gameplay/skill/wire_combat.go) | — |
| [wire_definition.go](../../../gameplay/skill/wire_definition.go) | `Tick`、`Definition`、`Cost`、`MemoryDeclaration`、`PhaseDefinition`、`PhaseEventsDefinition` |
| [wire_effect.go](../../../gameplay/skill/wire_effect.go) | `EffectDefinition`、`DamageEffectDefinition`、`HealEffectDefinition`、`ShieldEffectDefinition`、`AddStatusEffectDefinition`、`RemoveStatusEffectDefinition`、`ModifyStatusInstanceEffectDefinition`、`AttributeModifierEffectDefinition`、`ResourceEffectDefinition`、`SetMemoryEffectDefinition`、`AddMemoryEffectDefinition`、`ClearMemoryEffectDefinition`、`TeleportEffectDefinition`、`KnockbackEffectDefinition`、`PullEffectDefinition`、`StopMovementEffectDefinition`、`ModifyStateEffectDefinition`、`ModifyAbilityStateEffectDefinition`、`NumericTrackDefinition`、`ModifySpawnEffectDefinition`、`SummonEffectDefinition`、`DismissEffectDefinition`、`IssueEntityCommandEffectDefinition` |
| [wire_effect_result.go](../../../gameplay/skill/wire_effect_result.go) | `EffectResultDefinition` |
| [wire_flow.go](../../../gameplay/skill/wire_flow.go) | `FlowDefinition`、`SequenceFlowDefinition`、`ParallelFlowDefinition`、`IfFlowDefinition`、`RepeatFlowDefinition`、`WaitFlowDefinition`、`SelectFlowDefinition`、`EffectFlowDefinition`、`GotoFlowDefinition`、`FinishFlowDefinition`、`SpawnCallbacksDefinition` |
| [wire_input.go](../../../gameplay/skill/wire_input.go) | `InputSchemaDefinition`、`NoneInputSchemaDefinition`、`DirectionInputSchemaDefinition`、`PositionInputSchemaDefinition`、`EntityInputSchemaDefinition`、`DirectionPositionInputSchemaDefinition`、`EntityPositionInputSchemaDefinition`、`TwoPointInputSchemaDefinition`、`DragInputSchemaDefinition`、`PathInputSchemaDefinition` |
| [wire_motion.go](../../../gameplay/skill/wire_motion.go) | `SpawnDefinition`、`MotionDefinition`、`FrameDefinition`、`WorldFrameDefinition`、`FollowFrameDefinition`、`SteeringDefinition`、`TrackingSteeringDefinition`、`TrajectoryDefinition`、`StationaryTrajectoryDefinition`、`LinearTrajectoryDefinition`、`PathTrajectoryDefinition`、`OrbitTrajectoryDefinition`、`ParabolaTrajectoryDefinition`、`OffsetDefinition`、`ZigzagOffsetDefinition`、`CircularOffsetDefinition`、`MotionCollisionDefinition`、`CarryDefinition`、`CompletionDefinition`、`EndCompletionDefinition`、`PauseThenEndCompletionDefinition`、`BoomerangCompletionDefinition` |
| [wire_select.go](../../../gameplay/skill/wire_select.go) | `SelectDefinition`、`SelectOrderDefinition`、`SelectConsumeDefinition`、`SelectOneConsumeDefinition`、`SelectEachConsumeDefinition`、`ShapeDefinition`、`SingleShapeDefinition`、`CircleShapeDefinition`、`RingShapeDefinition`、`ConeShapeDefinition`、`LineShapeDefinition`、`RectangleShapeDefinition`、`RaycastShapeDefinition`、`ChainShapeDefinition`、`PathShapeDefinition`、`NearestValidShapeDefinition`、`AbilitySetShapeDefinition`、`StatusSetShapeDefinition`、`OwnedEntitiesShapeDefinition`、`FilterDefinition`、`FlagFilterDefinition`、`RelationFilterDefinition`、`StatusFilterDefinition`、`AttributeCompareFilterDefinition`、`GameplayTagFilterDefinition`、`LineOfSightFilterDefinition`、`AbilityTagFilterDefinition`、`AbilitySlotFilterDefinition`、`OwnedSourceSkillFilterDefinition`、`OwnedSourceCastFilterDefinition`、`OwnedSummonTickFilterDefinition`、`OwnedUnitTemplateFilterDefinition`、`OwnedEntityTagFilterDefinition`、`StatusInstanceFilterDefinition` |
| [wire_state.go](../../../gameplay/skill/wire_state.go) | `PersistentStateDefinition`、`StateLifetimeDefinition` |
| [wire_temporal.go](../../../gameplay/skill/wire_temporal.go) | `CaptureSnapshotEffectDefinition`、`RestoreSnapshotEffectDefinition` |
| [wire_visual.go](../../../gameplay/skill/wire_visual.go) | `SkillPresentation`、`VisualRef` |

### skill/combat

| 源码 | 导出类型 |
| --- | --- |
| [attributes.go](../../../gameplay/skill/combat/attributes.go) | `AttributeID`、`ModifierHandle`、`Modifier`、`AttributeBounds`、`AttributeSet`、`AttributeValue`、`AttributeBaseState` |
| [buffs.go](../../../gameplay/skill/combat/buffs.go) | `BuffID`、`BuffInstanceID`、`Tag`、`BuffStackPolicy`、`BuffSpec`、`BuffApplyOutcome`、`BuffInstance`、`BuffContainer`、`BuffContainerState` |
| [combat.go](../../../gameplay/skill/combat/combat.go) | — |
| [damage.go](../../../gameplay/skill/combat/damage.go) | `DamageType`、`Element`、`Combatant`、`DamageInput`、`DamageOutcome`、`Hooks`、`HealOutcome` |
| [roll.go](../../../gameplay/skill/combat/roll.go) | — |

### skill/combatcomponent

| 源码 | 导出类型 |
| --- | --- |
| [adapter.go](../../../gameplay/skill/combatcomponent/adapter.go) | `Resolver`、`RevisionSource`、`EffectEvent`、`HostAdapter` |
| [beat.go](../../../gameplay/skill/combatcomponent/beat.go) | `BeatConfig`、`BuffBeat`。`AttachBeat` / `BeatReg` 是 buff 的心跳驱动，契约见[时间与定时器的实现篇](10-time.md)的“技能与 Buff 的推进与驱动”一节 |
| [buff_stepper.go](../../../gameplay/skill/combatcomponent/buff_stepper.go) | `BuffDriveConfig`、`BuffStep`。`DriveBuffs` / `StepBuffs` / `StepBuffsToTick` / `BuffsPending` / `NextBuffDue` / `SyncBuffDriver` / `CloseBuffDriver` / `CurrentTick` 是与驱动无关的 buff 推进 |
| [component.go](../../../gameplay/skill/combatcomponent/component.go) | `CombatDao`、`CombatComponent`、`AttributeProjection` |
| [runtime_beat.go](../../../gameplay/skill/combatcomponent/runtime_beat.go) | `RuntimeBeatConfig`、`RuntimeBeat`。`NewRuntimeBeat`、`Close` 是 `skill.Stepper` 的心跳驱动 |
| [status_bridge.go](../../../gameplay/skill/combatcomponent/status_bridge.go) | `StatusBridge` |
| [state_bridge.go](../../../gameplay/skill/combatcomponent/state_bridge.go) | `StateBinding`。`BindStates`、`HasBuffTag` 把 buff 标签映射成 `gameplay/state` 的派生状态，契约见[时间与定时器的实现篇](10-time.md)“行为控制：Behavior、取代、冲突、冻结与状态”一节的第 9 条 |

### skill/examples/combat

| 源码 | 导出类型 |
| --- | --- |
| [main.go](../../../gameplay/skill/examples/combat/main.go) | — |

### skill/examples/fireball

| 源码 | 导出类型 |
| --- | --- |
| [main.go](../../../gameplay/skill/examples/fireball/main.go) | — |

### skill/examples/statusbridge

| 源码 | 导出类型 |
| --- | --- |
| [main.go](../../../gameplay/skill/examples/statusbridge/main.go) | — |

### skill/skillcompose

| 源码 | 导出类型 |
| --- | --- |
| [canonical.go](../../../gameplay/skill/skillcompose/canonical.go) | — |
| [catalog.go](../../../gameplay/skill/skillcompose/catalog.go) | `FeatureKey`、`FeatureKind`、`TransformKind`、`FeatureDescriptor`、`Catalog` |
| [contract.go](../../../gameplay/skill/skillcompose/contract.go) | `SkillCompositionContract`、`SourceGrant`、`SourceObligation`、`GenericPackageGrant`、`Constraint` |
| [contract_builder.go](../../../gameplay/skill/skillcompose/contract_builder.go) | — |
| [contract_validate.go](../../../gameplay/skill/skillcompose/contract_validate.go) | — |
| [diagnostic.go](../../../gameplay/skill/skillcompose/diagnostic.go) | `Diagnostic` |
| [doc.go](../../../gameplay/skill/skillcompose/doc.go) | — |
| [graph.go](../../../gameplay/skill/skillcompose/graph.go) | `CausalGraph` |
| [matcher.go](../../../gameplay/skill/skillcompose/matcher.go) | `Match` |
| [metric.go](../../../gameplay/skill/skillcompose/metric.go) | — |
| [policy.go](../../../gameplay/skill/skillcompose/policy.go) | `CompositionPolicy`、`CallerPolicy`、`PolicyIdentity`、`SourceIdentity`、`CompositionBudgets` |
| [profile.go](../../../gameplay/skill/skillcompose/profile.go) | `SkillProfile`、`FeatureOrigin`、`SelectionFact`、`Metrics` |
| [profile_extract.go](../../../gameplay/skill/skillcompose/profile_extract.go) | — |
| [prompt_view.go](../../../gameplay/skill/skillcompose/prompt_view.go) | `PromptContractView` |
| [validator.go](../../../gameplay/skill/skillcompose/validator.go) | `ValidationReport` |

### skill/skillsync

| 源码 | 导出类型 |
| --- | --- |
| [applier.go](../../../gameplay/skill/skillsync/applier.go) | `ApplyTransaction`、`ManifestConsumer`、`TransactionalManifestConsumer`、`StateConsumer`、`TransactionalStateConsumer`、`PresentationConsumer`、`TransactionalPresentationConsumer`、`ApplierOptions`、`ApplyResult`、`Applier` |
| [coordinator.go](../../../gameplay/skill/skillsync/coordinator.go) | `PacketPublisher`、`VisibilityPolicy`、`AllowAllVisibility`、`CoordinatorOptions`、`CoordinatorMetrics`、`Coordinator` |
| [file_outbox.go](../../../gameplay/skill/skillsync/file_outbox.go) | `FileOutboxStore`、`FileOutboxOptions` |
| [file_replace_unix.go](../../../gameplay/skill/skillsync/file_replace_unix.go) | — |
| [file_replace_windows.go](../../../gameplay/skill/skillsync/file_replace_windows.go) | — |
| [observability.go](../../../gameplay/skill/skillsync/observability.go) | `MetricSink`、`HealthOptions`、`HealthStatus` |
| [outbox.go](../../../gameplay/skill/skillsync/outbox.go) | `OutboxStore`、`OutboxDelete`、`BatchOutboxStore`、`OutboxRecord`、`RecordOutboxStore`、`BatchRecordOutboxStore`、`OutboxOptions`、`OutboxMetrics`、`Outbox` |
| [schema.go](../../../gameplay/skill/skillsync/schema.go) | `SchemaRange`、`SchemaMigrator`、`SchemaMigration`、`SchemaRegistry` |
| [skillsync.go](../../../gameplay/skill/skillsync/skillsync.go) | `RecordKind`、`Header`、`ManifestRecord`、`StateSnapshot`、`StateRecord`、`PresentationReset`、`PresentationRecord`、`Projector` |
| [visibility.go](../../../gameplay/skill/skillsync/visibility.go) | `EntityVisibilityEvaluator`、`VisibilityField`、`FieldVisibilityEvaluator`、`EntityVisibilityPolicy` |

### spatial

| 源码 | 导出类型 |
| --- | --- |
| [block_index.go](../../../infra/base/spatial/block_index.go) | `BlockIndex` |
| [geometry.go](../../../infra/base/spatial/geometry.go) | `Point`、`Rect` |
| [layout.go](../../../infra/base/spatial/layout.go) | `BlockLayout` |
| [pathfind.go](../../../infra/base/spatial/pathfind.go) | `Terrain`、`PathOptions` |
| [terrain.go](../../../infra/base/spatial/terrain.go) | `GridTerrain` |

</details>

## 5. 回归入口

改动前后跑这三个目录的测试：

```sh
go test ./gameplay/skill/... ./gameplay/attribute/... ./infra/base/spatial/...
```

只想跑某一类，用 `-run` 筛选。常用的几类：

| 关注点 | 筛选 |
| --- | --- |
| Host 能力与契约 | `-run 'Test.*Host'` |
| Spawn 生命周期 | `-run 'Test.*Spawn'` |
| checkpoint 与恢复 | `-run 'Test.*Checkpoint'` |
| 战斗结算 | `-run 'Test.*Combat'` |

看结果时以 PASS、FAIL、SKIP 为准。SKIP 不算通过。

`gameplay/skill/integration/sync-e2e` 有自己的 `go.mod`，上面的命令跑不到它，要进它的目录单独跑：

```sh
cd gameplay/skill/integration/sync-e2e && go test ./...
```

协议浸泡测试 `TestProtocolSoak` 默认跳过。要跑它，设 `ROOST_SYNC_SOAK=1`。默认跑 30 分钟，可以用 `ROOST_SYNC_SOAK_DURATION` 改，值按 Go 的时长格式写，比如 `5m`：

```sh
cd gameplay/skill/integration/sync-e2e
ROOST_SYNC_SOAK=1 ROOST_SYNC_SOAK_DURATION=5m go test -run TestProtocolSoak .
```

`go test` 默认 10 分钟超时。按默认的 30 分钟跑，要同时加上 `-timeout`，比如 `-timeout 40m`。

下面按包列出测试文件和其中的主要用例，方便找到已有的测试。

<details>
<summary>展开测试目录</summary>

### attribute

- [container_test.go](../../../gameplay/attribute/container_test.go)：`TestSnapshotHandsOutACopy`、`TestEmptyLayerAnswersInsteadOfPanicking`、`TestZeroSelectorIsBase`、`TestLayersAreIsolated`、`TestSnapshotCopiesUnderTheContainerLock`

### skill

- [ability_test.go](../../../gameplay/skill/ability_test.go)：`TestAbilityStateCooldownMutationClampsAndPreservesCast`、`TestAbilityStateReadAndMutationExecuteFromDSL`、`TestAbilityStateRejectsReadOnlyMutation`、`TestAbilityDisableOverlaysExpireIndependentlyAndDoNotCancelCast`、`TestAbilityAmmoMutationPreservesRechargeTimeline` 等
- [acceptance_test.go](../../../gameplay/skill/acceptance_test.go)：`TestAllFixturesParseCompileInspectAndRun`
- [area_test.go](../../../gameplay/skill/area_test.go)：`TestTargetValidity`、`TestAreaMembership`、`TestAreaMembershipRotatingMembersRemainBounded`、`TestAreaCallbackFinishStopsRemainingSignals`、`TestAreaFinalLeaveFinishSuppressesTerminalCallback` 等
- [cast_retention_test.go](../../../gameplay/skill/cast_retention_test.go)：`TestUncommittedFailedCastsStayWithinTheCompletedCastLimit`、`TestCheckpointCarriesTheCompletionOrderSeparately`、`TestRestoreCompletedCastOrderPrefersTheRecordedOrder`、`TestRestoredCompletionOrderDecidesWhichCastRetentionEvicts`、`TestReferencedCompletedCastsSurviveTheRetentionBound`
- [cast_terminal_test.go](../../../gameplay/skill/cast_terminal_test.go)：`TestFailedStartLeavesNoScheduledWorkForTheReusedCastID`、`TestCheckpointAfterFailedStartRestores`、`TestCancelCallbackFailureStillEndsTheCast`、`TestChargeReleaseFailureStillEndsTheCast`、`TestFailedToggleReleasesItsPolicySlot` 等
- [cast_window_test.go](../../../gameplay/skill/cast_window_test.go)：`TestCastWindowUsesExactPrepareCommitExecuteRecoveryTimeline`、`TestCastWindowCancelBeforeCommitUsesRefundPolicy`、`TestCastWindowExpressionsAreClampedToDeclaredBounds`、`TestCastWindowExpressionShapeRules`、`TestExternallyAuthoredHasteAttributeDrivesWindup` 等
- [checkpoint_test.go](../../../gameplay/skill/checkpoint_test.go)：`TestRuntimeCheckpointBytesAreDeterministic`、`TestRuntimeRestoresUnsortedLegacyCheckpointLists`、`TestCheckpointRestoreRejectsPhaseTimeoutTask`、`TestRuntimeCheckpointRestoresActiveTimelineDeterministically`、`TestRuntimeCheckpointRestoresActiveSpawns` 等
- [combat_test.go](../../../gameplay/skill/combat_test.go)：`TestCombatPipelineResolvesMitigationElementCriticalShieldAndDeath`、`TestDamageImmuneIsSuccessfulAndTagsDoNotAlias`
- [compile_authority_test.go](../../../gameplay/skill/compile_authority_test.go)：`TestCompileEnvironmentRejectsEmptyAuthority`、`TestAuthorityDigestChangesWithElementPolicy`、`TestVisualCatalogDoesNotChangeGameplayAuthorityDigest`、`TestAuthorityIdentityRequiresExactNonEmptyMatch`、`TestGameplayCatalogValidation` 等
- [compile_contract_test.go](../../../gameplay/skill/compile_contract_test.go)：`TestCompileRejectsSnapshotsThatCannotBeCapturedWhereTheyAreRead`、`TestSnapshotsCapturedAtTheirPointStillRun`、`TestCompileRejectsPassivesThatCanNeverActivate`、`TestPassivesWithEventInputsStillActivate`、`TestCompileRejectsSpawnsOnEffectsThatDoNotSummon` 等
- [compile_mutation_property_test.go](../../../gameplay/skill/compile_mutation_property_test.go)：`TestCompiledMutationsNeverHitProgramInvariant`、`TestCompiledMutationsChangeDigestWhenProgramChanges`
- [compile_mutation_race_test.go](../../../gameplay/skill/compile_mutation_race_test.go)：带 `race` 构建标签，只在 `go test -race` 时编译
- [compile_pass_branches_test.go](../../../gameplay/skill/compile_pass_branches_test.go)：`TestRandomPassBranches`、`TestTemporalPassBranches`、`TestGraphPassBranchesRunEveryReachablePhase`、`TestEffectResultPassBranches`、`TestProcPassResultFilterBranches` 等
- [compile_rules_test.go](../../../gameplay/skill/compile_rules_test.go)：`TestBudgetRejectsRepeatAboveLimit`、`TestCompileRejectsInvalidPhaseGraphs`、`TestCompileRejectsFallthroughEnterWithoutTimeout`、`TestCompileRejectsParallelFinish`、`TestCompileRejectsMaybeInitializedMemoryRead` 等
- [documentation_test.go](../../../gameplay/skill/documentation_test.go)：`TestUserGuideExamplesCompile`
- [effect_result_test.go](../../../gameplay/skill/effect_result_test.go)：`TestEffectResultDamageSuccessExecutesTypedBranch`、`TestEffectResultStateChangeCarriesDynamicBeforeAndAfter`、`TestEffectResultBlockedCombatStillUsesSuccessOutcome`、`TestEffectExpectedFailureFromMemoryHostUsesFailureBranch`、`TestEffectResultScopeRejectsInvalidFieldOutcomeAndEscape` 等
- [eval_context_test.go](../../../gameplay/skill/eval_context_test.go)：`TestCompileRejectsMemoryDefaultsReadingMemoryDeterministically`、`TestMemoryDefaultsReadingTheCastStillRun`、`TestCompileRejectsStateDefaultsThatCannotBeEvaluatedEverywhere`、`TestStateDefaultOfTheCasterRunsInCallbacks`、`TestCompileRejectsOptionalEntitiesInCachedReads` 等
- [executor_test.go](../../../gameplay/skill/executor_test.go)：`TestStartRefusesEachCorruptedProgramShape`、`TestExecutorRefusesNonBoolConditionsAndStopsRepeatOnBodyOutcome`、`TestExecutorRefusesSelectorsAndIterationTasksOutsideTheProgram`、`TestMemoryHostReadsAndDamageRefuseUnknownEntitiesAndForeignCatalogs`
- [fixed_math_test.go](../../../gameplay/skill/fixed_math_test.go)：`TestMulDivRoundedMatchesReference`、`TestIntegerDistanceMatchesReference`、`TestMotionMetricIsEuclidean`、`TestIsqrt64Floor`
- [fuzz_test.go](../../../gameplay/skill/fuzz_test.go)：`FuzzParseGeneratedNeverPanics`、`FuzzRestoreRuntimeCheckpointNeverPanics`
- [generated_definitions_compile_test.go](../../../gameplay/skill/generated_definitions_compile_test.go)：`TestGeneratedSkillDefinitionsCompileWithoutDiagnostics`
- [host_contract_test.go](../../../gameplay/skill/host_contract_test.go)：`TestNilHostAdvanceAndPassiveReturnError`、`TestCheckpointCapabilityFailureKeepsSentinel`、`TestHostAdmissionCacheRemainsBounded`、`TestHostCapabilityMissingIsRejectedAtCompileTime`、`TestRuntimeRefusesProgramsOutsideTheHostTable` 等
- [identity_test.go](../../../gameplay/skill/identity_test.go)：`TestProgramIdentityAndIndicesAreDeterministic`、`TestProgramIdentitySeparatesGameplayAndPresentation`、`TestVisualCatalogIdentityDoesNotChangeGameplayDigest`、`TestProgramIdentityIgnoresMemoryMapInsertionOrder`、`TestInspectReturnsStableCopies`
- [input_test.go](../../../gameplay/skill/input_test.go)：`TestInputSchemaVisibilityAndValidation`、`TestInputClampRangeDragAndBlockedPosition`、`TestInputPathBoundsSimplificationAndSnapshot`、`TestInputUpdateReplacesOnlyPortFieldAndPreservesCommitState`
- [lower_test.go](../../../gameplay/skill/lower_test.go)：`TestProgramDoesNotAliasDefinition`、`TestLowerProducesTypedDamageOperation`、`TestLowerPreservesStableInputSelectionAndRandomTables`、`TestLowerRefusesEveryUnresolvedLookup`
- [memory_host_test.go](../../../gameplay/skill/memory_host_test.go)：`TestHostCommandPayloadsAreNarrowAndTyped`、`TestMemoryHostPayCostsIsAtomic`、`TestMemoryHostSelectIsDeterministic`、`TestMemoryHostRaycastUsesHitDistanceThenStableCollider`、`TestMemoryHostStopSpawnIsIdempotent` 等
- [motion_test.go](../../../gameplay/skill/motion_test.go)：`TestMotionPipelineHasFixedStageOrder`、`TestMotionLinearTrajectoryRoundsHalfAwayFromZero`、`TestMotionPipelineAggregatesStageSignalsAndEmitsTargetLostOnce`、`TestMotionPayloadsControlTrajectoryAndSteering`、`TestMotionFixedSteeringAndOffsetsUseStableTrajectoryBase` 等
- [normalize_test.go](../../../gameplay/skill/normalize_test.go)：`TestNormalizeCreatesTypedDamageIR`、`TestNormalizeDefaultsTapPolicy`、`TestNormalizeWalkValuesVisitsEachSourceOnce`、`TestNormalizeDoesNotRetainMutableWireData`、`TestNormalizeRejectsInvalidIdentifiersWithSourcePath` 等
- [numeric_test.go](../../../gameplay/skill/numeric_test.go)：`TestNumericPropertyCatalogIsClosed`、`TestModifySpawnRejectsInvalidOwnershipOrValue`、`TestModifySpawnIsCallbackScopedAndDoesNotEmitWorldEffect`、`TestNumericCatalogAuthorityValidation`、`TestNumericCatalogRequiresExactCanonicalPolicyFacts` 等
- [owned_entity_test.go](../../../gameplay/skill/owned_entity_test.go)：`TestOwnedEntitySummonRegistersAuthoritativeIdentityAndTypedResult`、`TestOwnedEntitySummonBindingsAreTypedClampedAndCapabilityChecked`、`TestOwnedReplacementPoliciesAreStableAndAtomic`、`TestOwnedReplacementDistanceTieUsesSummonSequenceThenEntityID`、`TestOwnedReplacementLimitsPerSourceSkillAndTeam` 等
- [parse_test.go](../../../gameplay/skill/parse_test.go)：`TestParseGeneratedAcceptsDirectSkillRoot`、`TestParseGeneratedRejectsSkillJSONWrapper`、`TestParseGeneratedAcceptsRejection`、`TestParseRejectsDuplicateNestedKey`、`TestParseRejectsNonCanonicalJSON` 等
- [presentation_asset_cache_test.go](../../../gameplay/skill/presentation_asset_cache_test.go)：`TestVisualPlanCacheTrustFallbackAndRelease`、`TestVisualPlanCacheRejectsUntrustedCatalog`、`TestVisualPlanCacheRejectsDigestCollision`、`TestVisualPlanCacheSharesAssetUntilLastPlanEviction`、`TestVisualPlanCacheSharesResolvedFallbackAcrossDifferentPrimaryKeys` 等
- [presentation_test.go](../../../gameplay/skill/presentation_test.go)：`TestPresentationPlanExposesCastAndEffectMounts`、`TestRuntimePresentationEventsAreCommittedOrderedAndPollable`、`TestPresentationPollingReportsRetentionLoss`、`TestSpawnVisualCompilesAndEmitsLifecycle`、`TestRuntimeDoesNotEmitEffectPresentationForExpectedFailure` 等
- [production_limits_test.go](../../../gameplay/skill/production_limits_test.go)：`TestParseLimitsRejectWorkBeforeSemanticDecode`、`TestRuntimeRetentionIsBounded`、`TestClockMutationCarriesDerivedTimeWithoutEntityFanout`
- [random_test.go](../../../gameplay/skill/random_test.go)：`TestRuntimeRandomSelectionIgnoresCandidateInsertionOrder`、`TestBoundedRandomIsDeterministicAndBounded`、`TestCompileRandomSitesAreDeterministic`
- [replay_test.go](../../../gameplay/skill/replay_test.go)：`TestRecordingAndReplayHostMatchTypedInteractionOrder`、`TestRecordingReplayPreserveOwnedSummonLifecycle`、`TestRecordingReplayForwardOptionalWorldViews`
- [runtime_bounds_test.go](../../../gameplay/skill/runtime_bounds_test.go)：`TestQueueExternalEventRejectsAtTheQueueBoundInsteadOfFillingTheRootTable`、`TestPassiveCandidatesPastTheQueueBoundAreRejectedNotDropped`、`TestAbilityOverlayExpiriesDoNotPinRoots`、`TestTasksOfEndedCastsDoNotPinRoots`、`TestLegalConfigurationNeverReachesTheRootTableFallback` 等
- [runtime_cast_policy_test.go](../../../gameplay/skill/runtime_cast_policy_test.go)：`TestCastPolicyTogglePulsesAndSecondActivateReleases`、`TestHoldReleaseStopsPulsesAndStartsCooldown`、`TestChargeBelowMinimumCancelsAndSuccessfulReleasePaysOnce`、`TestAmmoPaymentStockAndSingleRechargeTimeline`、`TestToggleSustainFailureReleasesAndCancelStartsCooldown` 等
- [runtime_dispatch_test.go](../../../gameplay/skill/runtime_dispatch_test.go)：`TestQueueExternalEventRoutesWithoutRecursiveActivation`、`TestRouterCandidatesAreNormalizedBeforeEnqueue`、`TestUncoverablePassiveCandidateDoesNotStallTheEventStream`、`TestCostPaymentDispatchFailureDoesNotDropAPaidCast`、`TestDerivedEventPreservesRootAndSetsParent` 等
- [runtime_mutation_benchmark_test.go](../../../gameplay/skill/runtime_mutation_benchmark_test.go)：`BenchmarkStateMutationCommit1000Cooldowns`、`BenchmarkStateMutationCommit1000CooldownsTickAdvance`
- [runtime_mutation_verify_test.go](../../../gameplay/skill/runtime_mutation_verify_test.go)：没有独立用例。它让本包所有测试做过的增量提交，都和完整快照比对一次
- [runtime_sync_test.go](../../../gameplay/skill/runtime_sync_test.go)：`TestRuntimeValueJSONRoundTrip`、`TestRuntimeStateSnapshotAndEventCursorAreComplete`、`TestStateMutationsFoldExactlyIntoLaterSnapshot`、`TestStateMutationsAreCommittedBeforeWriteReturns`、`TestRedactRuntimeValueRecursivelyFiltersSensitiveReferences`
- [runtime_test.go](../../../gameplay/skill/runtime_test.go)：`TestRuntimeActivateExecutesTypedDamage`、`TestRuntimeExecutesSequenceRepeatIfAndMemory`、`TestRuntimeRejectsAuthorityMismatchWithoutSideEffects`、`TestRuntimeDoesNotRetainOrInterpretDefinition`、`TestRuntimeRejectsCompilerSemanticsAndInputBeforeSideEffects` 等
- [scheduler_test.go](../../../gameplay/skill/scheduler_test.go)：`TestSchedulerOrdersByDueTickThenSequence`、`TestRuntimeWaitExecutesExactlyAtDueTick`、`TestRuntimeRepeatIntervalExecutesExactCount`、`TestRuntimeSelectEachSuspensionRetainsIndependentLocalFrames`、`TestRuntimeStalePhaseTaskReleasesFrameOnce`
- [spawn_lifecycle_test.go](../../../gameplay/skill/spawn_lifecycle_test.go)：`TestSpawnLifecycleSettlesEveryTickFromCastToHandoffToStop`、`TestRefusedMotionStartStepLeavesNoHostSpawn`、`TestSpawnCallbacksShareTheCastRootForOncePerRoot`、`TestProcCastSpawnCallbacksKeepDepthAndRoot`、`TestCastingAreaFinishAtALaterTickFinishesTheCast` 等
- [spawn_partition_test.go](../../../gameplay/skill/spawn_partition_test.go)：`TestSpawnPartitionsFollowRecordFields`、`TestSpawnPartitionWritesStayInSpawnTable`
- [spawn_retention_test.go](../../../gameplay/skill/spawn_retention_test.go)：`TestStopSweepAbandonsAtTheStopPendingLimit`、`TestAbandonedSpawnsArePrunedOnlyAtTheEndOfAdvance`、`TestAbandonedSpawnIsVisibleToSyncConsistently`、`TestCastsWhoseSpawnsEndedStayWithinTheCompletedCastLimit`、`TestHandedOffSpawnsBeyondTheCompletedLimitStillRestore`
- [spawn_stop_test.go](../../../gameplay/skill/spawn_stop_test.go)：`TestEveryStopEntryDefersARefusedStopTheSameWay`、`TestSpawnStopEntriesAreRegistered`、`TestFailedStartRetriesTheStopItCouldNotFinish`、`TestStopPendingSurvivesCheckpointAndKeepsRetrying`、`TestPinnedCastsBeyondTheCompletedLimitStillRestore` 等
- [state_test.go](../../../gameplay/skill/state_test.go)：`TestPersistentStateSchemaLowersStablePrivateLayout`、`TestPersistentStateRejectsSharedDeclarationDuplicateEnumAndInvalidSnapshotScope`、`TestSharedStateUnknownHandleIsRejected`、`TestPersistentStateTypedReadAndMutationExecuteAcrossCasts`、`TestPersistentStatePrivateIdentityAndOwnerTargetIsolation` 等
- [status_instance_test.go](../../../gameplay/skill/status_instance_test.go)：`TestStatusSelectFiltersAndStableOrders`、`TestStatusOperationClosedSetClampCopyTransferAndExpiry`、`TestStatusDurationClampAppliesAtCreationAndCopy`、`TestStatusBatchSnapshotAndConsumerCannotSuspend`、`TestShieldStatusIsQueryableAndEmitsSingleAbsorbBreak` 等
- [status_test.go](../../../gameplay/skill/status_test.go)：`TestStatusRefreshStacksAndExpiresAtLogicalTick`、`TestAttributeModifierUsesAddThenMultiplyOrdering`、`TestAttributeModifierUsesCatalogRounding`、`TestStatusHonorsImmunityTenacitySourceRemovalAndDispel`
- [temporal_test.go](../../../gameplay/skill/temporal_test.go)：`TestTemporalProfileCompileRules`、`TestTemporalCatalogRejectsDuplicateProfileKey`、`TestTemporalCaptureFreezesProfileAuthorization`、`TestTemporalResultLayoutsAcceptHostExpectedFailures`、`TestTemporalRestoreResultProjectsFieldLists` 等
- [test_helpers_test.go](../../../gameplay/skill/test_helpers_test.go)：测试辅助函数
- [trace_test.go](../../../gameplay/skill/trace_test.go)：`TestTraceIsBoundedAndDoesNotChangeGameplay`、`TestTraceSinkIsDrainedOutsideGameplayAndFailuresAreIgnored`

### skill/combat

- [combat_test.go](../../../gameplay/skill/combat/combat_test.go)：`TestAttributeSetGrantRevokeIsExactlyReversible`、`TestAttributeSetObserverAndSnapshotOrder`、`TestBuffContainerStackRefreshDispelAndImmunity`、`TestBuffContainerTenacityAndExpiry`、`TestBuffExtendPolicyAccumulatesDuration` 等

### skill/combatcomponent

- [adapter_test.go](../../../gameplay/skill/combatcomponent/adapter_test.go)：`TestHostAdapterAppliesDamageWithEvents`、`TestHostAdapterHealShieldAndReads`、`TestHostAdapterShieldReportsEffectiveDeltaAndSkipsNoOpCommit`、`TestHostAdapterPayCostsIsAtomic`、`TestResourceCommandRefusesEachIllegalOperation` 等
- [beat_test.go](../../../gameplay/skill/combatcomponent/beat_test.go)、[runtime_beat_test.go](../../../gameplay/skill/combatcomponent/runtime_beat_test.go)、[buff_stepper_test.go](../../../gameplay/skill/combatcomponent/buff_stepper_test.go)：buff 和 Runtime 由心跳驱动，以及不走心跳时怎样驱动 buff。用例列表在[时间与定时器的实现篇](10-time.md)的“回归入口”一节
- [benchmark_test.go](../../../gameplay/skill/combatcomponent/benchmark_test.go)：`BenchmarkCombatRepeatedAttributeWrites`
- [component_test.go](../../../gameplay/skill/combatcomponent/component_test.go)：`TestNestUndoRollbackRestoresCombatStateExactly`、`TestCombatDaoPersistenceRoundTrip`、`TestNestUndoWorksThroughRealHandlers`、`TestCombatDaoProducesTransactionLocalMutationAndSyncMask`、`TestCombatMutationOutsideTransactionPanicsBeforeStateChange` 等
- [refusals_test.go](../../../gameplay/skill/combatcomponent/refusals_test.go)：`TestDetachedTransactionFailuresAreReturnedNotDereferenced`、`TestReadsAndPaymentsRefuseUnknownEntitiesAndUnmappedResources`、`TestCombatDaoRefusesForeignPersistedStateAndEmptyPatches`、`TestStatusBridgeRefusesToModifyABuffWithoutACatalogPolicy`
- [state_bridge_test.go](../../../gameplay/skill/combatcomponent/state_bridge_test.go)：`TestBuffTagsDriveDerivedStates`、`TestBindStatesRefusesBadBindings`、`TestLoadedBuffsReachBoundStatesOnInitFinish`
- [status_bridge_test.go](../../../gameplay/skill/combatcomponent/status_bridge_test.go)：`TestStatusBridgeAppliesStacksAndModifiers`、`TestStatusBridgeImmunityTenacityAndReplace`、`TestStatusBridgeRemoveAndDispel`、`TestStatusBridgeAttributeModifierIsIndependent`、`TestHostAdapterResourceCommand` 等

### skill/integration/sync-e2e

- [e2e_test.go](../../../gameplay/skill/integration/sync-e2e/e2e_test.go)：`TestCrashRecoveryThroughConfirmedFragmentedTransport`
- [soak_test.go](../../../gameplay/skill/integration/sync-e2e/soak_test.go)：`TestProtocolSoak`，要设 `ROOST_SYNC_SOAK=1` 才会跑

### skill/skillcompose

- [contract_test.go](../../../gameplay/skill/skillcompose/contract_test.go)：`TestContractCallerPolicyOnlyTightens`、`TestContractCanonicalOmitsDerivedPromptFields`、`TestCanonicalContractDoesNotMutateCaller`、`TestBuildContractRejectsUnboundSourceAuthority`、`TestBuildContractRefusesEachInvalidInput` 等
- [matcher_test.go](../../../gameplay/skill/skillcompose/matcher_test.go)：`TestMatcherIsDeterministic`
- [profile_test.go](../../../gameplay/skill/skillcompose/profile_test.go)：`TestProfileExtractionIsStableAndUsesInspectorFacts`
- [validator_test.go](../../../gameplay/skill/skillcompose/validator_test.go)：`TestValidateCandidateRejectsUngrantableGrowthAndDisconnectedFlow`、`TestValidateCandidateRejectsUngroundedFeatureOrigin`、`TestValidateCandidateExplainsBlankOrDuplicateSources`、`TestGrantedNonDamageEffectsAreValidCandidates`

### skill/skillsync

- [applier_test.go](../../../gameplay/skill/skillsync/applier_test.go)：`TestRejectedFullPacketDoesNotWedgeTheApplier`、`TestApplierRefusesConcurrentApplyStatesAndMisshapenRecords`、`TestNewApplierRefusesUnservableSchemas`、`TestApplierAdmissionRefusesEachMalformedPacket`、`TestApplierRecordRefusesHeaderAndDigestDisagreement`
- [coordinator_test.go](../../../gameplay/skill/skillsync/coordinator_test.go)：`TestCoordinatorRepairsPartialOutboxDeleteFailure`、`TestCoordinatorAckKeepsHistoryWhenOutboxDeleteFails`、`TestCoordinatorRejectsAckAheadBeforeDeletingOutbox`、`TestCoordinatorRepairsOutboxWhenHistoryAckFails`、`TestCoordinatorCloseKeepsHistoryWhenOutboxDeleteFails` 等
- [outbox_benchmark_test.go](../../../gameplay/skill/skillsync/outbox_benchmark_test.go)：`BenchmarkOutboxPutSameStream`
- [outbox_test.go](../../../gameplay/skill/skillsync/outbox_test.go)：`TestPutAndPutBatchReachTheSameAdmissionVerdict`、`TestOutboxFailureBlocksLaterPacketsInSameStream`、`TestOverageOutboxCanRestartPublishAndAcknowledge`、`TestIdleSweepPreservesUnacknowledgedDelivery`、`TestDiscardObserverCannotSucceedWithPublishInFlight` 等
- [presentation_source_test.go](../../../gameplay/skill/skillsync/presentation_source_test.go)：`TestPresentationResetSpawnEntryMatchesItsIncrementalEvent`、`TestSnapshotStartsPresentationAtCurrentRuntime`、`TestOutboxFailureDoesNotAppendTheSameSourceAgain`、`TestFullRecoveryAdvancesSourceCursor`
- [schema_test.go](../../../gameplay/skill/skillsync/schema_test.go)：`TestSchemaRegistryMigratesDeterministicShortestChain`、`TestSchemaRegistryRejectsInvalidAndMissingMigrations`、`TestNegotiateSchemaRequiresBothRangesToContainTheResult`
- [skillsync_test.go](../../../gameplay/skill/skillsync/skillsync_test.go)：`TestProjectorBuildsStronglyTypedPackets`、`TestApplierValidatesChainObserverAndManifestDependency`、`TestCoordinatorRetainsPublishFailureForRecovery`、`TestCoordinatorRequiresExplicitVisibilityPolicy`、`TestCoordinatorReclaimsViewLocksAndRequiresExplicitReopen` 等
- [visibility_test.go](../../../gameplay/skill/skillsync/visibility_test.go)：`TestVisibilityClockAndUnknownMutationFailClosed`、`TestPresentationResetFromRecoverHonoursVisibility`、`TestPresentationResetFromExpiredCursorHonoursVisibility`、`TestStateSnapshotAndDeltasHideTheSameAbility`、`TestRemoveMutationsOfInvisibleEntitiesAreFiltered`

### spatial

- [spatial_test.go](../../../infra/base/spatial/spatial_test.go)：`TestGridTerrainAtomicMovesAndBounds`、`TestDistanceOperationsDoNotOverflow`、`TestGridTerrainConcurrentAccessKeepsWritesConsistent`、`TestFindPath`、`TestFindPathDistinguishesBudgetFromNoPath` 等

</details>

## 6. 改动后的验证

- 只动一个包，跑这个包的测试。
- 行为变化跨了包，跑全仓测试。
- 涉及并发，再加 `-race` 跑一遍。
- 改了生成器，重新生成一次，确认生成结果没有漂移，再在实际使用生成结果的工程里验证。

容量承诺只能根据新的测量来改。性能数据看[性能报告](../../performance/README.md)。

## 限制

- handler 回滚不会撤回技能 `Runtime` 里的施法：把 `Start` / `Input` 放在 handler 的最后一步；回滚后心跳没挂上时，调一次 `Stepper.Sync` 或等下一次输入补上。
- `RuntimeCheckpoint` 升级格式后，旧版本 checkpoint 恢复会得到 `ErrCheckpointUnsupported`：升级前先排空在途施法。
- `CheckHostCapabilities` 会真的调用 Host（付零费、施加中性修正、步进并停止一个探针衍生物）：只在测试世界上跑，不要对线上世界跑。
