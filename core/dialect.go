package core

// 方言差异：目前只有「占位符写法」这一项真正影响 SQL 文本。
//
//	MySQL / ClickHouse → ?   （位置参数）
//	PostgreSQL         → $1  （编号参数，从 1 开始递增）
//
// 其它差异（LIMIT、字符串拼接、类型）由各 sources 包自己处理，不进 core：
// DataSet 只管模板渲染与参数绑定，不认识任何一种数据库。
type PlaceholderStyle int

const (
	// QuestionStyle 是 ? 风格（MySQL / ClickHouse / SQLite）。
	QuestionStyle PlaceholderStyle = iota
	// DollarStyle 是 $N 风格（PostgreSQL）。
	DollarStyle
)

func (s PlaceholderStyle) String() string {
	if s == DollarStyle {
		return "dollar"
	}
	return "question"
}

// placeholder 返回第 n 个参数（从 1 开始）的占位符文本。
func (s PlaceholderStyle) placeholder(n int) string {
	if s == DollarStyle {
		return "$" + itoa(n)
	}
	return "?"
}

// itoa 把小的正整数转成字符串（参数序号，避免为它引入 strconv）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
