package setting

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/validate"
)

var (
	groupPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	keyPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
)

type changes struct {
	GroupName   *string `json:"groupName,omitempty"`
	Key         *string `json:"key,omitempty"`
	Name        *string `json:"name,omitempty"`
	ValueType   *string `json:"valueType,omitempty"`
	Value       *string `json:"value,omitempty"`
	IsSecret    *bool   `json:"isSecret,omitempty"`
	Description *string `json:"description,omitempty"`
}

type record struct {
	GroupName, Key, Name, ValueType, Value, Description string
	IsSecret                                            bool
}

// 合并后校验最终值，改变类型时也必须满足新类型约束。
func (r *record) apply(in patch) error {
	wasSecret := r.IsSecret
	system.Assign(&r.GroupName, in.GroupName)
	system.Assign(&r.Key, in.Key)
	system.Assign(&r.Name, in.Name)
	system.Assign(&r.Description, in.Description)
	system.Assign(&r.ValueType, in.ValueType)
	system.Assign(&r.IsSecret, in.IsSecret)
	r.GroupName = strings.TrimSpace(r.GroupName)
	if r.GroupName == "" {
		r.GroupName = "general"
	}
	r.Key = strings.TrimSpace(r.Key)
	r.Name = strings.TrimSpace(r.Name)
	v := validate.New().When(!groupPattern.MatchString(r.GroupName), "groupName", "分组格式无效").
		When(!keyPattern.MatchString(r.Key), "key", "参数键格式无效").
		Required("name", r.Name).MaxRunes("name", r.Name, 128).MaxRunes("description", r.Description, 500)
	// 脱敏回显的空串不能覆盖旧值，也不能作为解除敏感标记的凭据。
	switch {
	case in.ClearValue:
		v.When(r.ValueType != "string", "clearValue", "仅字符串可清空")
		r.Value = ""
	case wasSecret && !r.IsSecret && (in.Value == nil || *in.Value == ""):
		return v.Add("value", "取消敏感标记必须提供新值或明确清空").Err()
	case in.Value != nil && !(wasSecret && r.IsSecret && *in.Value == ""):
		r.Value = *in.Value
	}
	switch r.ValueType {
	case "string":
		v.When(len(r.Value) > 16384, "value", "字符串不能超过 16384 字节")
	case "number":
		n, err := strconv.ParseFloat(r.Value, 64)
		v.When(err != nil || math.IsNaN(n) || math.IsInf(n, 0), "value", "必须为有限数字")
	case "boolean":
		validate.OneOf(v, "value", r.Value, "true", "false")
	case "json":
		v.When(len(r.Value) > 32768 || !json.Valid([]byte(r.Value)), "value", "必须为不超过 32768 字节的有效 JSON")
	default:
		v.Add("valueType", "不支持的值类型")
	}
	return v.Err()
}
