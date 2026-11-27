package core

import (
	"encoding/json"
	"fmt"
)

// TrustLevel 表示对 AI 的信任程度，决定它被允许执行哪些副作用。
//
// 三档递进，语义以「对用户界面的影响」为准，而不是以技术手段为准：
//
//	TrustGuide  —— 只能看，以及在界面上标注位置（画框指引）
//	TrustAssist —— 额外可以填写输入、在输出区写提示（不提交）
//	TrustAct    —— 额外可以点击按钮、提交表单、触发服务端 API
//
// 为什么按副作用分档而不是按工具类型：用户能理解的边界是
// 「它会不会替我做事」，而不是「它调了 fill 还是 click」。
type TrustLevel int

const (
	// TrustGuide 是最低档：只读 + 指引。
	TrustGuide TrustLevel = 1
	// TrustAssist 允许填写输入与写提示，但不提交。
	TrustAssist TrustLevel = 2
	// TrustAct 允许提交与触发服务端 API。
	TrustAct TrustLevel = 3
)

// String 返回可读名称（用于日志、错误消息与管理面）。
func (t TrustLevel) String() string {
	switch t {
	case TrustGuide:
		return "guide"
	case TrustAssist:
		return "assist"
	case TrustAct:
		return "act"
	default:
		return fmt.Sprintf("trust(%d)", int(t))
	}
}

// ParseTrustJSON 解析协议里的 trustLevel 字段。
//
// 客户端可能发 "act" 也可能发 3 —— 两种都必须接受。
// 历史 bug：字段声明为 string，收到数字时**整条消息解码失败**
// 并被静默丢弃（trust.set 从未生效，按钮形同失效）。
func ParseTrustJSON(raw json.RawMessage) (TrustLevel, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	// 先尝试字符串
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return ParseTrustLevel(s)
	}
	// 再尝试数字
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		if n == 0 {
			return 0, nil
		}
		if n < 1 || n > 3 {
			return 0, fmt.Errorf("invalid trust level %d: must be 1, 2, or 3", n)
		}
		return TrustLevel(n), nil
	}
	return 0, fmt.Errorf("invalid trustLevel: %s", string(raw))
}

// ParseTrustLevel 解析配置里的字符串。
//
// 空字符串返回 0（表示「未指定」），由调用方决定默认值。
func ParseTrustLevel(s string) (TrustLevel, error) {
	switch s {
	case "":
		return 0, nil
	case "guide":
		return TrustGuide, nil
	case "assist":
		return TrustAssist, nil
	case "act":
		return TrustAct, nil
	default:
		return 0, fmt.Errorf("invalid trust level %q: must be guide, assist, or act", s)
	}
}

// Clamp 把越界值收敛到有效范围（1..3）。
func (t TrustLevel) Clamp() TrustLevel {
	if t < TrustGuide {
		return TrustGuide
	}
	if t > TrustAct {
		return TrustAct
	}
	return t
}

// Allows 报告当前信任度是否足以执行需要 need 的操作。
func (t TrustLevel) Allows(need TrustLevel) bool {
	return t.Clamp() >= need.Clamp()
}

// ErrTrustInsufficient 是信任度不足时的错误码。
const ErrTrustInsufficient = "TRUST_INSUFFICIENT"
