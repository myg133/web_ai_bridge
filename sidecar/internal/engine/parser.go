package engine

// parserFactory 按配置里的 parser 名返回构造器。
//
// 必须与 config.knownParsers 保持一致：配置校验通过即一定能构造成功。
func parserFactory(name string) (func() Parser, bool) {
	switch name {
	case "pi":
		return func() Parser { return piParser{} }, true
	case "codex":
		return func() Parser { return codexParser{} }, true
	case "raw_text":
		return func() Parser { return rawTextParser{} }, true
	}
	return nil, false
}
