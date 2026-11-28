package main

import "strings"

// multiFlag 是可重复的字符串 flag（用于 --route 多次指定）。
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ";") }

// Set 由 flag 包在每次出现该 flag 时调用一次。
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}
