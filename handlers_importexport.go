package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

import (
	"todoapp/internal/config"
	"todoapp/internal/db"
	"todoapp/internal/response"
	"todoapp/internal/utils"
)

func toImportString(v interface{}) string {
	if v == nil {
		return ""
	}

	switch val := v.(type) {
	case string:
		return val
	case float64:
		return fmt.Sprintf("%f", val)
	case int64:
		return fmt.Sprintf("%d", val)
	case bool:
		if val {
			return "true"
		}
		return "false"
	case int:
		return fmt.Sprintf("%d", val)
	default:
		return ""
	}
}

// handleImport 导入任务（JSON/CSV），跳过非法行，返回导入/跳过计数
func handleImport(w http.ResponseWriter, r *http.Request) {
	userID := getUserIDFromContext(r.Context())
	if userID == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	userIDInt, err := strconv.Atoi(userID)
	if err != nil {
		response.ErrorResponse(w, "无效的用户ID", http.StatusBadRequest)
		return
	}

	// 解析 multipart/form-data
	err = r.ParseMultipartForm(10 << 20)
	if err != nil {
		response.ErrorResponse(w, "文件过大或格式错误", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		response.ErrorResponse(w, "未找到文件", http.StatusBadRequest)
		return
	}
	defer func() { _ = file.Close() }()

	if file == nil {
		response.ErrorResponse(w, "文件不能为空", http.StatusBadRequest)
		return
	}

	// 获取格式
	format := r.FormValue("format")
	if format == "" {
		header.Filename = strings.ToLower(header.Filename)
		if strings.HasSuffix(header.Filename, ".csv") {
			format = "csv"
		} else if strings.HasSuffix(header.Filename, ".json") {
			format = "json"
		} else {
			format = "json"
		}
	}

	var tasks []map[string]interface{}
	var importedCount, skippedCount int

	// 分类解析（匹配或自动创建，整批复用映射缓存，JSON/CSV 共用）：
	// 显式 category_id（须属于当前用户）优先，其次按名称匹配/创建，失败回退"未分类"
	nameToCatID := map[string]int64{}
	if existing, cerr := db.GetCategories(db.DB, userIDInt); cerr == nil {
		for _, c := range existing {
			nameToCatID[c.Name] = c.ID
		}
	}
	resolveCategory := func(name string) int64 {
		if id, ok := nameToCatID[name]; ok {
			return id
		}
		created, cerr := db.CreateCategory(userIDInt, name)
		if cerr != nil {
			// 重名被并发创建/触顶等：仅记日志并回退未分类，不阻断导入
			log.Printf("导入自动创建分类 %q 失败: %v", name, cerr)
			return 0
		}
		nameToCatID[created.Name] = created.ID
		return created.ID
	}

	if format == "json" {
		// 解析JSON
		var jsonTasks []map[string]interface{}
		if err := json.NewDecoder(file).Decode(&jsonTasks); err != nil {
			log.Printf("JSON解析失败: %v", err)
			response.ErrorResponse(w, "JSON解析失败", http.StatusBadRequest)
			return
		}

		for _, jsonTask := range jsonTasks {
			task := map[string]interface{}{
				"local_id":    toImportString(jsonTask["local_id"]),
				"title":       toImportString(jsonTask["title"]),
				"description": toImportString(jsonTask["description"]),
				"status":      toImportString(jsonTask["status"]),
				"priority":    toImportString(jsonTask["priority"]),
				"due_at":      toImportString(jsonTask["due_at"]),
				// sort_order 保留原始数值类型（float64），BatchInsertTasks 内做数值/字符串兼容
				"sort_order":           jsonTask["sort_order"],
				"recurrence_type":      toImportString(jsonTask["recurrence_type"]),
				"recurrence_series_id": toImportString(jsonTask["recurrence_series_id"]),
			}

			// 分类：显式 ID 须属于当前用户（防越权引用），否则按名称匹配/创建
			categoryID := int64(0)
			if v, ok := jsonTask["category_id"].(float64); ok && v > 0 {
				if exists, cerr := db.CategoryExistsForUser(db.DB, userIDInt, int64(v)); cerr == nil && exists {
					categoryID = int64(v)
				}
			}
			if categoryID == 0 {
				if catName := strings.TrimSpace(toImportString(jsonTask["category"])); catName != "" {
					categoryID = resolveCategory(catName)
				}
			}
			task["category_id"] = categoryID

			// 与新增/同步接口复用同一套字段校验：非法行跳过并计数，不污染数据库。
			// 历史导入只判断标题非空，超长标题/非法枚举/坏日期会直接入库
			if msg := validateTaskFields(
				toImportString(task["title"]), toImportString(task["description"]),
				toImportString(task["status"]), toImportString(task["priority"]), toImportString(task["due_at"]),
			); msg != "" {
				log.Printf("导入跳过非法任务: %s", msg)
				skippedCount++
				continue
			}
			tasks = append(tasks, task)
		}
	} else if format == "csv" {
		// 解析CSV
		reader := utils.NewCSVReader(file)
		csvRecords, err := reader.ReadAll()
		if err != nil {
			log.Printf("CSV解析失败: %v", err)
			response.ErrorResponse(w, "CSV解析失败", http.StatusBadRequest)
			return
		}

		for _, record := range csvRecords {
			title := record["title"]
			if title == "" {
				skippedCount++
				continue
			}

			description := record["description"]
			status := record["status"]
			if status == "" {
				status = "todo"
			}
			priority := record["priority"]
			if priority == "" {
				priority = "medium"
			}

			// 与 JSON 路径一致：复用字段校验，非法行跳过并计数
			if msg := validateTaskFields(title, description, status, priority, record["due_at"]); msg != "" {
				log.Printf("导入跳过非法 CSV 任务: %s", msg)
				skippedCount++
				continue
			}

			// 分类：按导出列的分类名匹配/自动创建（空 = 未分类）
			categoryID := int64(0)
			if catName := strings.TrimSpace(record["category"]); catName != "" {
				categoryID = resolveCategory(catName)
			}

			// 与 JSON 路径一致：local_id 留空交给 DB 层用密码学随机源生成，
			// 不再在 handler 层用 UnixNano 拼可预测 ID
			task := map[string]interface{}{
				"local_id":             "",
				"title":                title,
				"description":          description,
				"status":               status,
				"priority":             priority,
				"due_at":               record["due_at"],
				"sort_order":           record["sort_order"],
				"recurrence_type":      record["recurrence_type"],
				"recurrence_series_id": record["recurrence_series_id"],
				"category_id":          categoryID,
			}
			tasks = append(tasks, task)
		}
	} else {
		response.ErrorResponse(w, "不支持的格式，请使用json或csv", http.StatusBadRequest)
		return
	}

	if len(tasks) == 0 {
		response.ErrorResponse(w, "没有可导入的任务数据", http.StatusBadRequest)
		return
	}

	// 批量插入
	insertedIDs, dbSkipped, err := db.BatchInsertTasks(userIDInt, tasks)
	if err != nil {
		log.Printf("批量插入失败: %v", err)
		response.ErrorResponse(w, "导入失败", http.StatusInternalServerError)
		return
	}

	skippedCount += dbSkipped
	importedCount = len(insertedIDs)

	// 记录导入审计日志
	if err := db.LogExportAction(userIDInt, "import", format, importedCount); err != nil {
		log.Printf("记录导入审计日志错误: %v", err)
	}

	response.SuccessResponse(w, map[string]interface{}{
		"status":       "imported",
		"imported":     importedCount,
		"skipped":      skippedCount,
		"inserted_ids": insertedIDs,
	}, http.StatusOK)
}

// handleExport 导出数据（任务）为 JSON 或 CSV 格式

func handleExport(w http.ResponseWriter, r *http.Request) {
	// 从上下文获取用户 ID
	userID := getUserIDFromContext(r.Context())
	if userID == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	userIDInt, err := strconv.Atoi(userID)
	if err != nil {
		response.ErrorResponse(w, "无效的用户ID", http.StatusBadRequest)
		return
	}

	// 导出可能耗时较长(大库流式输出),放宽本条响应的写超时:
	// 全局 WriteTimeout 仅 15s,大导出会被中途截断。不支持时回退到全局超时。
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Minute))

	t := r.URL.Query().Get("type")
	if t != "tasks" {
		response.ErrorResponse(w, "不支持的导出类型", http.StatusBadRequest)
		return
	}

	format := strings.ToLower(r.URL.Query().Get("format"))
	if format == "" {
		format = "json"
	}

	// 分类 ID→名称映射（整次导出复用）：导出附带分类名供导入回环，空串 = 未分类
	nameByID := map[int64]string{}
	if cats, cerr := db.GetCategories(db.DB, userIDInt); cerr == nil {
		for _, c := range cats {
			nameByID[c.ID] = c.Name
		}
	}

	if format == "json" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", "attachment;filename=tasks.json")

		streaming := config.EnvBool("EXPORT_STREAMING_ENABLED", true)
		var buffered []map[string]interface{}
		first := true
		writeJSONTask := func(task map[string]interface{}) error {
			if !first {
				_, _ = w.Write([]byte(",\n"))
			}
			first = false
			return json.NewEncoder(w).Encode(task)
		}

		_, _ = w.Write([]byte("[\n"))
		if err := db.GetTasksStreaming(userIDInt, 100, func(batch []map[string]interface{}) error {
			for _, task := range batch {
				// 附带分类名（未分类为空串）；category_id 原值保留
				if v, ok := task["category_id"].(int64); ok {
					task["category"] = nameByID[v]
				}
			}
			if !streaming {
				// 非流式模式：全部载入内存后统一写出
				buffered = append(buffered, batch...)
				return nil
			}
			for _, task := range batch {
				if err := writeJSONTask(task); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			// "[" 已先行写出（流式与非流式均是）：此时再调 ErrorResponse 会把第二个
			// 状态行写进响应体，客户端拿到损坏文件。只记日志并中止流，客户端可检测截断重试
			log.Printf("JSON 导出中途失败 user_id=%d: %v", userIDInt, err)
			return
		}
		if !streaming {
			for _, task := range buffered {
				if err := writeJSONTask(task); err != nil {
					log.Printf("JSON 导出写出失败 user_id=%d: %v", userIDInt, err)
					return
				}
			}
		}
		_, _ = w.Write([]byte("\n]"))

		if streaming {
			log.Printf("用户 %d 流式导出任务到 JSON 格式", userIDInt)
		} else {
			log.Printf("用户 %d 导出任务到 JSON 格式（非流式，共 %d 条）", userIDInt, len(buffered))
		}
		return
	}

	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment;filename=tasks.csv")

		// 写入UTF-8 BOM（Excel兼容）
		_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

		// 使用CSVStreamer进行流式写入（EXPORT_STREAMING_ENABLED=false 时先缓存再统一写出）
		streaming := config.EnvBool("EXPORT_STREAMING_ENABLED", true)
		var buffered []map[string]interface{}
		normalizeTask := func(task map[string]interface{}) {
			if task["description"] == nil {
				task["description"] = ""
			}
			// 分类名（未分类为空串）；与 CSVStreamer.WriteRow 末列 "category" 位置对齐
			if v, ok := task["category_id"].(int64); ok {
				task["category"] = nameByID[v]
			}
		}
		streamer := utils.NewCSVStreamer(w)
		// streamer.Close 无返回值（仅写收尾），无需错误检查
		defer streamer.Close()

		headers := []string{
			"id", "local_id", "server_version", "title", "description",
			"status", "priority", "due_at", "created_at", "updated_at",
			"completed_at", "is_deleted", "last_modified",
			"sort_order", "recurrence_type", "recurrence_series_id", "category",
		}
		if err := streamer.WriteHeader(headers); err != nil {
			// BOM 已先行写出：写响应头错误已无意义，只记日志并中止流（与中途失败一致）
			log.Printf("CSV 导出表头写入失败 user_id=%d: %v", userIDInt, err)
			return
		}

		totalExported := 0
		if err := db.GetTasksStreaming(userIDInt, 100, func(batch []map[string]interface{}) error {
			if !streaming {
				buffered = append(buffered, batch...)
				return nil
			}
			for _, task := range batch {
				normalizeTask(task)
				if err := streamer.WriteRow(task); err != nil {
					return err
				}
			}
			totalExported += len(batch)
			return nil
		}); err != nil {
			// BOM 与表头已先行写出：中途失败只记日志并中止流，避免把第二个状态行写进响应体
			log.Printf("CSV 导出中途失败 user_id=%d: %v", userIDInt, err)
			return
		}
		if !streaming {
			for _, task := range buffered {
				normalizeTask(task)
				if err := streamer.WriteRow(task); err != nil {
					log.Printf("CSV 导出写出失败 user_id=%d: %v", userIDInt, err)
					return
				}
			}
			totalExported += len(buffered)
		}

		// 记录导出审计日志
		if err := db.LogExportAction(userIDInt, "tasks", format, totalExported); err != nil {
			log.Printf("记录导出审计日志错误: %v", err)
		}

		log.Printf("用户 %d 流式导出了 %d 个任务到 CSV 格式（分批: 100条/批）", userIDInt, totalExported)
		return
	}

	response.ErrorResponse(w, "未知的格式", http.StatusBadRequest)
}
