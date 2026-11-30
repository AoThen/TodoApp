package types

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNewValidationResult(t *testing.T) {
	vr := NewValidationResult()
	if !vr.Valid {
		t.Error("new result should be valid")
	}
	if len(vr.Errors) != 0 {
		t.Errorf("errors len = %d, want 0", len(vr.Errors))
	}
}

func TestValidationResult_AddError(t *testing.T) {
	vr := NewValidationResult()
	vr.AddError("title", "标题不能为空", "")

	if vr.Valid {
		t.Error("after AddError should be invalid")
	}
	if len(vr.Errors) != 1 {
		t.Fatalf("errors len = %d, want 1", len(vr.Errors))
	}
	if vr.Errors[0].Field != "title" {
		t.Errorf("field = %q, want title", vr.Errors[0].Field)
	}
	if vr.Errors[0].Message != "标题不能为空" {
		t.Errorf("message = %q, want 标题不能为空", vr.Errors[0].Message)
	}
}

func TestValidationResult_GetFirstError(t *testing.T) {
	vr := NewValidationResult()
	if got := vr.GetFirstError(); got != "" {
		t.Errorf("no errors should return empty, got %q", got)
	}

	vr.AddError("a", "first", 1)
	vr.AddError("b", "second", 2)
	if got := vr.GetFirstError(); got != "first" {
		t.Errorf("first error = %q, want first", got)
	}
}

func TestValidationResult_ToJSON(t *testing.T) {
	vr := NewValidationResult()
	vr.AddError("title", "标题不能为空", "")

	data, err := vr.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON error: %v", err)
	}

	var decoded ValidationResult
	if err := json.Unmarshal([]byte(data), &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Valid {
		t.Error("decoded valid should be false after AddError")
	}
	if len(decoded.Errors) != 1 {
		t.Errorf("decoded errors len = %d, want 1", len(decoded.Errors))
	}
	if decoded.Errors[0].Field != "title" {
		t.Errorf("decoded field = %q, want title", decoded.Errors[0].Field)
	}
}

func TestRequiredField(t *testing.T) {
	err := RequiredField("title", "标题", "")
	if err == nil {
		t.Error("empty value should return error")
	}
	if err.Field != "title" || err.Message != "标题不能为空" {
		t.Errorf("unexpected error: %+v", err)
	}
	if err := RequiredField("title", "标题", "x"); err != nil {
		t.Errorf("non-empty should return nil, got %+v", err)
	}
}

func TestValidateMaxLength(t *testing.T) {
	// 不超长
	if err := ValidateMaxLength("title", "标题", "abc", 3); err != nil {
		t.Errorf("within limit should be nil, got %+v", err)
	}

	// 超长：中文按 rune 计数，每个汉字算 1 个字符
	err := ValidateMaxLength("title", "标题", "中文测试", 3)
	if err == nil {
		t.Error("over limit should return error")
	}
	if err.Field != "title" {
		t.Errorf("field = %q, want title", err.Field)
	}
	if err.Value != "中文测试" {
		t.Errorf("value = %q, want 中文测试", err.Value)
	}
	if !strings.Contains(err.Message, "标题") || !strings.Contains(err.Message, "3") || !strings.Contains(err.Message, "个字符") {
		t.Errorf("message should contain field name, max length and 个字符: %q", err.Message)
	}
}

func TestValidateEmailFormat(t *testing.T) {
	// 当前为占位实现，恒返回 nil；测试锁定当前行为，后续实现真实校验时同步更新
	if err := ValidateEmailFormat("not-an-email"); err != nil {
		t.Errorf("current stub should return nil, got %+v", err)
	}
	if err := ValidateEmailFormat(""); err != nil {
		t.Errorf("current stub should return nil for empty, got %+v", err)
	}
}

func TestValidateOneOf(t *testing.T) {
	allowed := []string{"todo", "done", "archived"}

	if err := ValidateOneOf("status", "状态", "todo", allowed); err != nil {
		t.Errorf("in range should return nil, got %+v", err)
	}

	err := ValidateOneOf("status", "状态", "unknown", allowed)
	if err == nil {
		t.Error("out of range should return error")
	}
	if err.Field != "status" {
		t.Errorf("field = %q, want status", err.Field)
	}
	if !strings.Contains(err.Message, "todo") || !strings.Contains(err.Message, "done") {
		t.Errorf("message should list allowed values: %q", err.Message)
	}
}
