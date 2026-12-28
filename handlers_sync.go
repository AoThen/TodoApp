package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

import (
	"todoapp/internal/db"
	"todoapp/internal/response"
	"todoapp/internal/types"
	wsclient "todoapp/internal/websocket"
)

// conflictRecord 待记录的同步冲突（事务提交后统一落库，避免事务内跨连接写锁竞争）
type conflictRecord struct {
	localID  string
	serverID int64
	reason   string
}

// conflictOptions 返回冲突解决选项；删除/重复插入场景没有"合并"语义
func conflictOptions(includeMerge bool) []types.ConflictResolution {
	if includeMerge {
		return []types.ConflictResolution{types.ConflictKeepServer, types.ConflictKeepClient, types.ConflictMerge}
	}
	return []types.ConflictResolution{types.ConflictKeepServer, types.ConflictKeepClient}
}

// payloadString 从 delta payload 安全读取字符串字段
func payloadString(p map[string]interface{}, key string) (string, bool) {
	if v, ok := p[key].(string); ok {
		return v, true
	}
	return "", false
}

// collectTaskExtra 从 delta payload 提取"显式携带才更新"的扩展字段（手动排序/循环任务），
// 缺省字段由 UpdateTaskWithVersion 保持原值，避免旧客户端 payload 误清服务端已有配置
func collectTaskExtra(payload map[string]interface{}) *db.TaskExtraFields {
	extra := &db.TaskExtraFields{}
	if v, ok := payload["sort_order"].(float64); ok {
		sortOrder := v
		extra.SortOrder = &sortOrder
	}
	if v, ok := payload["recurrence_type"].(string); ok {
		// 非空且非法的规则直接丢弃（保持服务端原值），避免脏数据入库；空串表示清除循环，允许
		if v == "" || db.IsValidRecurrenceRule(v) {
			recurrenceType := v
			extra.RecurrenceType = &recurrenceType
		}
	}
	if v, ok := payload["recurrence_series_id"].(string); ok {
		series := v
		extra.RecurrenceSeriesID = &series
	}
	if v, ok := payload["category_id"].(float64); ok {
		// 显式携带才更新（客户端任务快照一般总是携带）；负值归 0，删除态由调用方 normalize 兜底
		catID := int64(v)
		if catID < 0 {
			catID = 0
		}
		extra.Category = &catID
	}
	return extra
}

// normalizeSyncCategory 同步通道分类归一：负值或"已不存在的分类"（如他端删除、
// 离线期间分类被删）落回"未分类"，不拒绝整条 delta——分类是低频配置数据，
// 任务编辑不因分类失效而滞留 delta 队列（与 REST 严格 400 通道区分）
func normalizeSyncCategory(tx *sql.Tx, userID int, catID int64) int64 {
	if catID <= 0 {
		return 0
	}
	exists, err := db.CategoryExistsForUser(tx, userID, catID)
	if err != nil {
		// 数据库检查失败不静默丢数据：保留原值，后续写入失败会整体回滚并触发重试
		return catID
	}
	if !exists {
		return 0
	}
	return catID
}

// afterTaskUpdate 处理任务更新后的循环任务衍生逻辑：
// - 客户端设置了循环规则但未带系列 ID 时，服务端补齐
// - 状态从非 done 迁移到 done 时，物化下一次 occurrence（失败仅记录日志，不阻断同步主体）
func afterTaskUpdate(q *sql.Tx, userID int, taskID int64, oldStatus, newStatus string, extra *db.TaskExtraFields) {
	if extra != nil && extra.RecurrenceType != nil && db.IsValidRecurrenceRule(*extra.RecurrenceType) {
		if _, err := db.EnsureRecurrenceSeriesID(q, userID, taskID); err != nil {
			log.Printf("补齐循环系列 ID 失败: task_id=%d %v", taskID, err)
		}
	}
	if newStatus == "done" && oldStatus != "done" {
		if err := db.MaterializeNextTx(q, userID, taskID); err != nil {
			log.Printf("生成循环任务下一次失败: task_id=%d %v", taskID, err)
		}
	}
}

// appendVersionConflict 抢锁竞争（ErrConflict）回执：本次变更按版本不符走冲突流程，
// 不覆盖他人刚写入的版本。智能合并与正常更新两条路径共用同一回执口径。
func appendVersionConflict(conflicts *[]map[string]interface{}, pendingConflicts *[]conflictRecord, clientChanges *[]map[string]interface{}, localID string, serverID int64, oldVer int) {
	*clientChanges = append(*clientChanges, map[string]interface{}{
		"local_id": localID, "server_id": serverID, "op": "update",
		"reason": "version_conflict",
	})
	*pendingConflicts = append(*pendingConflicts, conflictRecord{localID: localID, serverID: serverID, reason: "intelligent_merge"})
	*conflicts = append(*conflicts, map[string]interface{}{
		"local_id":       localID,
		"server_id":      serverID,
		"reason":         "intelligent_merge",
		"server_version": oldVer,
		"resolution":     "并发修改，待客户端重试",
		"options":        conflictOptions(true),
	})
}

// taskUpdateEcho 组装一次成功更新下发的 server_changes 条目（智能合并与正常更新共用）
func taskUpdateEcho(id int64, newVer int, title, description, status, priority string, categoryID int64, completedAt string, now time.Time) map[string]interface{} {
	return map[string]interface{}{
		"id": id, "server_version": newVer, "title": title, "description": description,
		"status": status, "priority": priority, "updated_at": now.Format(time.RFC3339), "is_deleted": false,
		"completed_at": completedAt, "category_id": categoryID,
	}
}

// taskDeleteEcho 组装一次成功软删除下发的 server_changes 条目（冲突删除与正常删除共用）
func taskDeleteEcho(id int64, newVer int, now time.Time) map[string]interface{} {
	return map[string]interface{}{
		"id": id, "server_version": newVer, "is_deleted": true, "updated_at": now.Format(time.RFC3339),
	}
}

func handleSync(w http.ResponseWriter, r *http.Request, wsHub *wsclient.Hub) {
	var s syncReq
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		response.ErrorResponse(w, "错误的请求", http.StatusBadRequest)
		return
	}

	// 从上下文获取用户 ID（已认证的用户）
	userIDStr := getUserIDFromContext(r.Context())
	if userIDStr == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	userID, err := strconv.Atoi(userIDStr)
	if err != nil {
		response.ErrorResponse(w, "无效的用户 ID", http.StatusUnauthorized)
		return
	}

	// 单批 delta 数量上限（与批量删除的 500 条对齐）：单事务持有 SQLite 写锁过久会
	// 阻塞其他用户全部写请求（busy_timeout 耗尽后开始报错），客户端须分批发送
	if len(s.Changes) > 500 {
		response.ErrorResponse(w, "单次同步最多 500 条变更，请分批同步", http.StatusBadRequest)
		return
	}

	now := time.Now().UTC()

	// ✅ 使用事务保护同步操作：所有 insert/update/delete 均在事务内执行，任一失败整体回滚
	tx, err := db.DB.BeginTx(r.Context(), nil)
	if err != nil {
		log.Printf("事务开始失败: %v", err)
		response.ErrorResponse(w, "事务开始失败", http.StatusInternalServerError)
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	serverChanges := []map[string]interface{}{}
	clientChanges := []map[string]interface{}{}
	conflicts := []map[string]interface{}{}
	pendingConflicts := []conflictRecord{}

	// syncFail 同步过程中任一变更失败：整体回滚并返回 500，客户端保留 delta 队列稍后重试
	syncFail := func(errLog string, err error) {
		log.Printf("%s: %v", errLog, err)
		response.ErrorResponse(w, "同步失败，请稍后重试", http.StatusInternalServerError)
	}

	for _, c := range s.Changes {
		op := strings.ToLower(c.Op)

		switch op {
		case "insert":
			title := ""
			description := ""
			status := "todo"
			priority := "medium"

			if v, ok := c.Payload["title"].(string); ok {
				title = v
			}
			if v, ok := c.Payload["description"].(string); ok {
				description = v
			}
			if v, ok := c.Payload["status"].(string); ok {
				status = v
			}
			if v, ok := c.Payload["priority"].(string); ok {
				priority = v
			}

			// 修复：插入路径必须读取 due_at，否则安卓端带截止日期的新任务会丢失 due_at；
			// 同时透传手动排序与循环任务字段
			dueAt, hasDueAt := payloadString(c.Payload, "due_at")
			dueAtArg := interface{}(nil)
			if hasDueAt && dueAt != "" {
				dueAtArg = dueAt
			}
			sortOrderVal := 0.0
			if v, ok := c.Payload["sort_order"].(float64); ok {
				sortOrderVal = v
			}
			recurrenceType, hasRecurrence := payloadString(c.Payload, "recurrence_type")
			recurrenceSeriesID, _ := payloadString(c.Payload, "recurrence_series_id")
			if hasRecurrence && db.IsValidRecurrenceRule(recurrenceType) {
				if recurrenceSeriesID == "" {
					recurrenceSeriesID, err = db.NewSeriesID()
					if err != nil {
						syncFail("生成循环系列 ID 失败", err)
						return
					}
				}
			} else {
				recurrenceType = ""
				recurrenceSeriesID = ""
			}
			// 分类：同步通道容错——携带的 ID 若已不存在（他端删除/离线期间失效）落回未分类，
			// 不拒绝该条 delta，避免任务编辑因分类失效滞留队列
			var categoryID int64
			if v, ok := c.Payload["category_id"].(float64); ok {
				categoryID = int64(v)
			}
			categoryID = normalizeSyncCategory(tx, userID, categoryID)

			// 输入字段校验：缺标题或非法 title/status/priority/due_at 的单条 delta
			// 拒绝并回执 server_id=0（客户端据此清理滞留 delta），不阻塞同批其他变更
			msg := ""
			if title == "" {
				msg = "任务标题不能为空"
			} else {
				msg = validateTaskFields(title, description, status, priority, dueAt)
			}
			if msg != "" {
				log.Printf("同步插入校验失败，拒绝该条 delta: local_id=%s %s", c.LocalID, msg)
				clientChanges = append(clientChanges, map[string]interface{}{
					"local_id": c.LocalID, "server_id": int64(0), "op": "insert",
					"reason": "validation_error",
				})
				continue
			}

			// ✅ 检查 local_id 是否已存在（幂等判定）
			existingID, _, checkErr := db.TaskExistsByLocalID(tx, userID, c.LocalID)
			if checkErr != nil && !errors.Is(checkErr, sql.ErrNoRows) {
				syncFail("检查 local_id 失败", checkErr)
				return
			}
			// local_id 是客户端生成的稳定唯一标识：同名 delta 只可能是同一变更的重发
			// （同步响应丢失/超时后重试，离线同步常见场景）。
			// 历史实现生成"副本"新任务，重发 N 次就产生 N 条重复数据；
			// 现改为幂等回执既有任务，重发不再产生新行。
			// 空 local_id 不做匹配（历史数据存在空串 local_id，误判会把多条数据合并）
			if checkErr == nil && existingID > 0 && c.LocalID != "" {
				existVer, _, _, _, _, _, _, _, verErr := db.GetTaskForSync(tx, userID, existingID)
				if verErr != nil {
					existVer = 0
				}
				log.Printf("insert delta 重发幂等回执: local_id=%s 复用 server_id=%d ver=%d", c.LocalID, existingID, existVer)
				clientChanges = append(clientChanges, map[string]interface{}{
					"local_id": c.LocalID, "server_id": existingID, "op": "insert",
					"reason": "duplicate_insert",
					// 既有任务当前版本：客户端回写本地版本必须用它，
					// 若重置为 1 会导致后续 update 的 CV 永远失配、反复产生虚假冲突
					"server_version": existVer,
				})
				continue
			} else {
				// 正常插入：变更序列与插入同事务分配，供其他设备增量拉取
				insertSeq, seqErr := db.AllocChangeSeq(tx, userID)
				if seqErr != nil {
					syncFail("分配变更序列失败", seqErr)
					return
				}
				// 完成时间服务端推导：创建即 done 记当前时间，客户端携带的 completed_at 忽略
				var insertCompletedAt string
				if status == "done" {
					insertCompletedAt = now.Format(time.RFC3339)
				}
				res, insertErr := tx.Exec(
					"INSERT INTO tasks (user_id, local_id, server_version, title, description, status, priority, due_at, is_deleted, created_at, updated_at, last_modified, completed_at, sort_order, recurrence_type, recurrence_series_id, category_id, change_seq) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
					userID, c.LocalID, 1, title, description, status, priority, dueAtArg, now, now, now, insertCompletedAt, sortOrderVal, recurrenceType, recurrenceSeriesID, categoryID, insertSeq,
				)

				if insertErr == nil {
					if serverID, err2 := res.LastInsertId(); err2 == nil {
						serverChanges = append(serverChanges, map[string]interface{}{
							"id": serverID, "server_version": 1, "title": title, "updated_at": now.Format(time.RFC3339),
							"description": description, "status": status, "priority": priority, "is_deleted": false,
							"due_at": dueAtArg, "completed_at": insertCompletedAt, "sort_order": sortOrderVal,
							"recurrence_type": recurrenceType, "recurrence_series_id": recurrenceSeriesID,
							"category_id": categoryID,
						})
						clientChanges = append(clientChanges, map[string]interface{}{
							"local_id": c.LocalID, "server_id": serverID, "op": "insert",
							"server_version": 1,
						})
					}
				} else {
					syncFail("插入任务失败", insertErr)
					return
				}
			}

		case "update":
			if idVal, ok := c.Payload["id"].(float64); ok {
				id := int64(idVal)

				// 客户端携带的截止日期（nil 表示本次不更新 due_at）
				var clientDueAt *string
				if v, ok := c.Payload["due_at"].(string); ok {
					clientDueAt = &v
				}

				// 字段级校验：payload 中携带的 title/description/status/priority/due_at 非法时，
				// 拒绝该条 delta 并回执 server_id=0（客户端清理滞留 delta），不阻塞同批其他变更
				cTitle, _ := c.Payload["title"].(string)
				cDesc, _ := c.Payload["description"].(string)
				cStatus, _ := c.Payload["status"].(string)
				cPriority, _ := c.Payload["priority"].(string)
				cDueAt, _ := c.Payload["due_at"].(string)
				if msg := validateTaskFields(cTitle, cDesc, cStatus, cPriority, cDueAt); msg != "" {
					log.Printf("同步更新校验失败，拒绝该条 delta: local_id=%s id=%v %s", c.LocalID, idVal, msg)
					// 回执真实 server_id：旧客户端按"server_id>0 → 清 delta 保留任务"处理；
					// 若回 0 会被旧客户端误判为"任务已删"而软删本地任务（数据丢失）
					clientChanges = append(clientChanges, map[string]interface{}{
						"local_id": c.LocalID, "server_id": id, "op": op,
						"reason": "validation_error",
					})
					continue
				}

				// ✅ 获取服务器当前版本和数据（校验任务归属，防止越权修改他人任务）
				oldVer, serverTitle, serverDesc, serverStatus, serverPriority, serverCategory, isDeleted, serverCompletedAt, queryErr := db.GetTaskForSync(tx, userID, id)

				if queryErr != nil {
					if errors.Is(queryErr, sql.ErrNoRows) {
						// 任务不存在（从未同步或已硬删）：回执 server_id=0 供客户端清理滞留 delta，不阻塞同批其他变更
						log.Printf("跳过不存在的任务 delta: local_id=%s id=%v", c.LocalID, idVal)
						clientChanges = append(clientChanges, map[string]interface{}{
							"local_id": c.LocalID, "server_id": int64(0), "op": op,
							"reason": "not_found",
						})
						continue
					}
					syncFail("查询任务失败", queryErr)
					return
				}

				if isDeleted {
					// 任务已被他端软删：拒绝该 update delta，防止更新 echo 把已删任务复活
					// （taskUpdateEcho 恒回 is_deleted:false，与 delete 分支 already_deleted 防护口径对齐）。
					// 回执 already_deleted（server_id=0）供客户端清理滞留 delta；删除态随下方增量拉取送达本地
					log.Printf("跳过已软删任务的 update delta: local_id=%s id=%v", c.LocalID, idVal)
					clientChanges = append(clientChanges, map[string]interface{}{
						"local_id": c.LocalID, "server_id": int64(0), "op": op,
						"reason": "already_deleted",
					})
					continue
				}

				newVer := oldVer + 1

				// ✅ 版本检查和冲突检测
				if c.CV != oldVer {
					log.Printf("检测到冲突: client_version=%d, server_version=%d", c.CV, oldVer)

					// 获取客户端更新（记录字段是否显式出现在 delta 中，用于字段级冲突明细）
					clientTitle := ""
					clientDesc := ""
					clientStatus := serverStatus
					hasTitle := false
					hasDesc := false

					if v, ok := c.Payload["title"].(string); ok {
						clientTitle = v
						hasTitle = true
					}
					if v, ok := c.Payload["description"].(string); ok {
						clientDesc = v
						hasDesc = true
					}
					if v, ok := c.Payload["status"].(string); ok {
						clientStatus = v
					}

					// ✅ 智能合并
					mergedTitle, mergedDesc, mergedStatus := intelligentMerge(serverTitle, serverDesc, serverStatus, map[string]interface{}{
						"title":       clientTitle,
						"description": clientDesc,
						"status":      clientStatus,
					})

					// 应用合并结果；priority 缺省保持服务端原值（拖拽排序等 delta 不携带该字段，禁止重置为默认值）
					priority := serverPriority
					if v, ok := c.Payload["priority"].(string); ok {
						priority = v
					}

					// 手动排序/循环字段：显式携带才更新，避免缺省 payload 误清已有配置
					extra := collectTaskExtra(c.Payload)

					// 分类：显式携带取客户端值（越界值容错落回未分类），缺省保持服务端原值（同 priority 语义）
					category := serverCategory
					if extra.Category != nil {
						category = normalizeSyncCategory(tx, userID, *extra.Category)
						extra.Category = &category
					}

					// 完成时间服务端推导：按合并前后状态迁移计算，客户端携带值忽略
					derivedCompletedAt := db.DeriveCompletedAt(serverStatus, mergedStatus, true, now)
					mergeCompletedAt := serverCompletedAt
					if derivedCompletedAt != nil {
						mergeCompletedAt = *derivedCompletedAt
					}

					updateErr := db.UpdateTaskWithVersion(tx, userID, id, mergedTitle, mergedDesc, mergedStatus, priority, clientDueAt, derivedCompletedAt, newVer, extra, oldVer)
					if updateErr != nil {
						if errors.Is(updateErr, db.ErrConflict) {
							// 抢锁竞争：读取旧版本之后其他请求已修改该任务。
							// 重读当前版本，本次变更按版本不符走冲突流程，不覆盖他人写入
							log.Printf("更新遭遇并发版本冲突: local_id=%s id=%v oldVer=%d", c.LocalID, idVal, oldVer)
							appendVersionConflict(&conflicts, &pendingConflicts, &clientChanges, c.LocalID, id, oldVer)
							continue
						}
						syncFail("应用合并结果失败", updateErr)
						return
					} else {
						afterTaskUpdate(tx, userID, id, serverStatus, mergedStatus, extra)
						serverChanges = append(serverChanges, taskUpdateEcho(id, newVer, mergedTitle, mergedDesc, mergedStatus, priority, category, mergeCompletedAt, now))
						clientChanges = append(clientChanges, map[string]interface{}{
							"local_id": c.LocalID, "server_id": id, "op": "update",
						})

						// 字段级冲突明细：仅列出客户端显式修改且与服务端不同的字段
						fieldConflicts := []types.FieldLevelConflict{}
						if hasTitle && clientTitle != serverTitle {
							fieldConflicts = append(fieldConflicts, types.FieldLevelConflict{FieldName: "title", ServerValue: serverTitle, ClientValue: clientTitle})
						}
						if hasDesc && clientDesc != serverDesc {
							fieldConflicts = append(fieldConflicts, types.FieldLevelConflict{FieldName: "description", ServerValue: serverDesc, ClientValue: clientDesc})
						}
						if clientStatus != serverStatus {
							fieldConflicts = append(fieldConflicts, types.FieldLevelConflict{FieldName: "status", ServerValue: serverStatus, ClientValue: clientStatus})
						}

						// 记录冲突（事务提交后落库）
						pendingConflicts = append(pendingConflicts, conflictRecord{localID: c.LocalID, serverID: id, reason: "intelligent_merge"})
						conflicts = append(conflicts, map[string]interface{}{
							"local_id":       c.LocalID,
							"server_id":      id,
							"reason":         "intelligent_merge",
							"server_version": newVer,
							"resolution":     "智能合并",
							"options":        conflictOptions(true),
							"conflicts":      fieldConflicts,
							"merged_data": map[string]interface{}{
								"title":       mergedTitle,
								"description": mergedDesc,
								"status":      mergedStatus,
							},
						})
					}
				} else {
					// 正常更新
					// delta 通道携带的是本地全量快照：显式空标题 = 用户主动清空，放行（与
					// REST PATCH 的严格 400 通道区分——那里的空值语义是"未提供"而非"清空"）。
					// validateTaskFields 跳过空串即此决策，勿改为拒绝：拒绝会让本地已清空的
					// 任务 delta 永远滞留
					title := serverTitle
					description := serverDesc
					status := serverStatus
					// priority 缺省保持服务端原值（拖拽排序等 delta 不携带该字段，禁止重置为默认值）
					priority := serverPriority

					if v, ok := c.Payload["title"].(string); ok {
						title = v
					}
					if v, ok := c.Payload["description"].(string); ok {
						description = v
					}
					if v, ok := c.Payload["status"].(string); ok {
						status = v
					}
					if v, ok := c.Payload["priority"].(string); ok {
						priority = v
					}

					// 手动排序/循环字段：显式携带才更新，避免缺省 payload 误清已有配置
					extra := collectTaskExtra(c.Payload)

					// 分类：显式携带取客户端值（越界值容错落回未分类），缺省保持服务端原值（同 priority 语义）
					category := serverCategory
					if extra.Category != nil {
						category = normalizeSyncCategory(tx, userID, *extra.Category)
						extra.Category = &category
					}

					// 完成时间服务端推导：按更新前后状态迁移计算，客户端携带值忽略
					derivedCompletedAt := db.DeriveCompletedAt(serverStatus, status, true, now)
					normalCompletedAt := serverCompletedAt
					if derivedCompletedAt != nil {
						normalCompletedAt = *derivedCompletedAt
					}

					updateErr := db.UpdateTaskWithVersion(tx, userID, id, title, description, status, priority, clientDueAt, derivedCompletedAt, newVer, extra, oldVer)
					if updateErr != nil {
						if errors.Is(updateErr, db.ErrConflict) {
							log.Printf("更新遭遇并发版本冲突: local_id=%s id=%v oldVer=%d", c.LocalID, idVal, oldVer)
							appendVersionConflict(&conflicts, &pendingConflicts, &clientChanges, c.LocalID, id, oldVer)
							continue
						}
						syncFail("更新任务失败", updateErr)
						return
					} else {
						afterTaskUpdate(tx, userID, id, serverStatus, status, extra)
						serverChanges = append(serverChanges, taskUpdateEcho(id, newVer, title, description, status, priority, category, normalCompletedAt, now))
						clientChanges = append(clientChanges, map[string]interface{}{
							"local_id": c.LocalID, "server_id": id, "op": "update",
						})
					}
				}
			} else {
				// payload 缺少服务端任务 ID（如本地 insert 尚未确认即产生更新）：
				// 回执给客户端以便其清理滞留 delta，避免重复重发
				clientChanges = append(clientChanges, map[string]interface{}{
					"local_id": c.LocalID, "server_id": int64(0), "op": op,
					"reason": "missing_id",
				})
			}

		case "delete":
			if idVal, ok := c.Payload["id"].(float64); ok {
				id := int64(idVal)

				oldVer, _, _, _, _, _, isDeleted, _, queryErr := db.GetTaskForSync(tx, userID, id)

				if queryErr != nil {
					if errors.Is(queryErr, sql.ErrNoRows) {
						// 任务不存在：回执 server_id=0 + reason:not_found
						log.Printf("跳过不存在的任务删除 delta: local_id=%s id=%v", c.LocalID, idVal)
						clientChanges = append(clientChanges, map[string]interface{}{
							"local_id": c.LocalID, "server_id": int64(0), "op": op,
							"reason": "not_found",
						})
						continue
					}
					syncFail("查询任务失败", queryErr)
					return
				}

				newVer := oldVer + 1

				// ✅ 版本检查和冲突检测
				if c.CV != oldVer {
					log.Printf("删除冲突检测: client_version=%d, server_version=%d", c.CV, oldVer)

					if isDeleted {
						// 服务器已删除，忽略客户端删除；回执 server_id=0 供客户端清理滞留 delta，
						// 否则该 delta 每次同步都会重发
						clientChanges = append(clientChanges, map[string]interface{}{
							"local_id": c.LocalID, "server_id": int64(0), "op": op,
							"reason": "already_deleted",
						})
						continue
					} else {
						// 冲突：客户端想删除但服务器有更新
						// 策略：软删除，记录冲突
						deleteErr := db.SoftDeleteTaskWithVersion(tx, userID, id, newVer)
						if deleteErr != nil {
							syncFail("删除任务失败", deleteErr)
							return
						} else {
							serverChanges = append(serverChanges, taskDeleteEcho(id, newVer, now))
							clientChanges = append(clientChanges, map[string]interface{}{
								"local_id": c.LocalID, "server_id": id, "op": "delete",
							})

							// 记录冲突：服务器被标记为删除（事务提交后落库）
							pendingConflicts = append(pendingConflicts, conflictRecord{localID: c.LocalID, serverID: id, reason: "delete_while_modified"})
							conflicts = append(conflicts, map[string]interface{}{
								"local_id":       c.LocalID,
								"server_id":      id,
								"reason":         "delete_while_modified",
								"server_version": newVer,
								"options":        conflictOptions(false),
							})
						}
					}
				} else {
					// 正常删除
					deleteErr := db.SoftDeleteTaskWithVersion(tx, userID, id, newVer)
					if deleteErr != nil {
						syncFail("删除任务失败", deleteErr)
						return
					} else {
						serverChanges = append(serverChanges, taskDeleteEcho(id, newVer, now))
						clientChanges = append(clientChanges, map[string]interface{}{
							"local_id": c.LocalID, "server_id": id, "op": "delete",
						})
					}
				}
			} else {
				// payload 缺少服务端任务 ID：回执给客户端以便其清理滞留 delta
				clientChanges = append(clientChanges, map[string]interface{}{
					"local_id": c.LocalID, "server_id": int64(0), "op": op,
					"reason": "missing_id",
				})
			}
		}
	}

	// ✅ 增量拉取 + 水位：在提交前、事务内完成。
	// 拉取条件：change_seq 大于 last_cursor（游标 0 = 首次同步拉全量历史，客户端按 server_id 幂等回放）。
	// 本请求刚写入的任务（insert/update/软删 echo）与拉取结果按 ID 去重，避免冗余下发。
	// 必须在事务内读：与并发同用户同步提交经 SQLite 写锁串行化，其序列必大于本事务水位，
	// 下一轮拉取必然送达；若提交后做两次独立读，并发提交会插入其间隙，水位跳过未送达变更。
	echoed := make(map[int64]struct{}, len(serverChanges))
	for _, sc := range serverChanges {
		if id, ok := sc["id"].(int64); ok {
			echoed[id] = struct{}{}
		}
	}
	changed, batchMax, hasMore, err := db.GetTasksChangedSinceSeq(tx, userID, s.LastCursor)
	if err != nil {
		syncFail("增量拉取失败", err)
		return
	}
	for _, ch := range changed {
		if id, ok := ch["id"].(int64); ok {
			if _, dup := echoed[id]; dup {
				continue
			}
		}
		serverChanges = append(serverChanges, ch)
	}

	// Read in the same transaction so we cannot acknowledge unseen changes.
	nextCursor, err := db.GetMaxChangeSeq(tx, userID)
	if err != nil {
		syncFail("读取同步水位失败", err)
		return
	}
	if nextCursor < s.LastCursor {
		nextCursor = s.LastCursor
	}
	if hasMore {
		// 部分拉取（批次拉满）：游标只推进到本批头部，余量由客户端下一轮续拉。
		// 旧客户端不消费 has_more，同样经 last_cursor 逐页推进，语义向后兼容；
		// 全量拉完时游标才推进到服务端整体水位
		nextCursor = batchMax
	}
	resp, err := json.Marshal(map[string]interface{}{
		"server_changes": serverChanges,
		"client_changes": clientChanges,
		"last_cursor":    nextCursor,
		"conflicts":      conflicts,
		// 为 true 时表示本批拉满上限、尚有余量：客户端以 last_cursor 为游标立即续拉
		"has_more": hasMore,
	})
	if err != nil {
		syncFail("编码同步结果失败", err)
		return
	}

	// ✅ 显式提交事务
	if err = tx.Commit(); err != nil {
		log.Printf("事务提交失败: %v", err)
		response.ErrorResponse(w, "同步失败", http.StatusInternalServerError)
		return
	}
	committed = true

	// 事务提交后统一记录冲突，避免事务内跨连接写 conflicts 表的锁竞争
	for _, pc := range pendingConflicts {
		recordConflict(pc.localID, pc.serverID, pc.reason, userID)
	}

	// 发送同步结果通知：仅冲突时落库+推送。
	// 无冲突的"同步完成"不落库——多设备自动同步每轮触发会灌爆 notifications 表
	// 且在通知列表刷屏。被拒回执（reason 非空）不计入成功数，避免虚高
	if len(conflicts) > 0 {
		syncedCount := 0
		for _, cc := range clientChanges {
			if _, rejected := cc["reason"]; !rejected {
				syncedCount++
			}
		}
		_, _ = sendNotificationToUser(userID, "sync_conflict", "同步完成但存在冲突", fmt.Sprintf("成功同步 %d 个任务，但检测到 %d 个冲突", syncedCount, len(conflicts)), "high", wsHub)
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(resp)
}

// handleInitPairing 初始化配对，请求服务器生成配对密钥
