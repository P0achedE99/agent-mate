package agentkit

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// calculatorTool 是内置计算器工具：自己实现的安全表达式求值，
// 只支持白名单里的运算符、函数与常量，其他一律报错。
type calculatorTool struct{}

// NewCalculatorTool 构造内置计算器工具。
func NewCalculatorTool() Tool { return &calculatorTool{} }

func (t *calculatorTool) Name() string { return "calculator" }

func (t *calculatorTool) Description() string {
	return "进行精确的数学计算。当需要算术运算、乘方、取余、三角函数、开方、对数等数学求值时使用。" +
		"参数 expression 是数学表达式，支持 + - * / % ^、括号、一元负号，" +
		"函数 sin cos tan sqrt ln log exp abs round floor ceil，常量 pi、e。"
}

func (t *calculatorTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"expression":{"type":"string","description":"数学表达式，例如 (1+2)*3 或 sqrt(2)"}},"required":["expression"]}`)
}

func (t *calculatorTool) Sensitive() bool { return false }

func (t *calculatorTool) Execute(_ context.Context, args json.RawMessage) (ToolResult, error) {
	var a struct {
		Expression string `json:"expression"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败：expression 需要作为字符串放在 JSON 对象里传入")
	}
	expr := strings.TrimSpace(a.Expression)
	if expr == "" {
		return ToolResult{}, fmt.Errorf("表达式不能为空")
	}
	v, err := EvalExpression(expr)
	if err != nil {
		return ToolResult{}, err
	}
	s := formatCalcNumber(v)
	return ToolResult{
		Content: expr + " = " + s,
		Summary: "计算结果 " + s,
	}, nil
}

// EvalExpression 安全地解析并求值一个数学表达式。
// 语法：expr := term (('+'|'-') term)*；term := unary (('*'|'/'|'%') unary)*；
// unary := '-' unary | power；power := primary ('^' unary)?（右结合）；
// primary := 数字 | 常量（pi、e）| 函数调用 | 括号表达式。其他写法一律报错。
func EvalExpression(expr string) (float64, error) {
	p := &calcParser{src: expr}
	v, err := p.parseExpr()
	if err != nil {
		return 0, err
	}
	p.skipSpace()
	if p.pos < len(p.src) {
		return 0, fmt.Errorf("表达式格式不正确：位置 %d 有多余的字符", p.pos)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("计算结果无效或超出范围")
	}
	return v, nil
}

type calcParser struct {
	src string
	pos int
}

func (p *calcParser) skipSpace() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func (p *calcParser) peek() (byte, bool) {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0, false
	}
	return p.src[p.pos], true
}

func (p *calcParser) parseExpr() (float64, error) {
	v, err := p.parseTerm()
	if err != nil {
		return 0, err
	}
	for {
		c, ok := p.peek()
		if !ok || (c != '+' && c != '-') {
			return v, nil
		}
		p.pos++
		rhs, err := p.parseTerm()
		if err != nil {
			return 0, err
		}
		if c == '+' {
			v += rhs
		} else {
			v -= rhs
		}
	}
}

func (p *calcParser) parseTerm() (float64, error) {
	v, err := p.parseUnary()
	if err != nil {
		return 0, err
	}
	for {
		c, ok := p.peek()
		if !ok || (c != '*' && c != '/' && c != '%') {
			return v, nil
		}
		p.pos++
		rhs, err := p.parseUnary()
		if err != nil {
			return 0, err
		}
		switch c {
		case '*':
			v *= rhs
		case '/':
			if rhs == 0 {
				return 0, fmt.Errorf("除数不能为零")
			}
			v /= rhs
		case '%':
			if rhs == 0 {
				return 0, fmt.Errorf("取余的除数不能为零")
			}
			v = math.Mod(v, rhs)
		}
	}
}

func (p *calcParser) parseUnary() (float64, error) {
	c, ok := p.peek()
	if ok && c == '-' {
		p.pos++
		v, err := p.parseUnary()
		if err != nil {
			return 0, err
		}
		return -v, nil
	}
	if ok && c == '+' {
		// 容忍显式正号
		p.pos++
		return p.parseUnary()
	}
	return p.parsePower()
}

func (p *calcParser) parsePower() (float64, error) {
	base, err := p.parsePrimary()
	if err != nil {
		return 0, err
	}
	if c, ok := p.peek(); ok && c == '^' {
		p.pos++
		// 乘方右结合，且允许 2^-3 这样的指数
		exp, err := p.parseUnary()
		if err != nil {
			return 0, err
		}
		return math.Pow(base, exp), nil
	}
	return base, nil
}

func (p *calcParser) parsePrimary() (float64, error) {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0, fmt.Errorf("表达式不完整")
	}
	c := p.src[p.pos]
	switch {
	case c == '(':
		p.pos++
		v, err := p.parseExpr()
		if err != nil {
			return 0, err
		}
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return 0, fmt.Errorf("括号不匹配")
		}
		p.pos++
		return v, nil
	case (c >= '0' && c <= '9') || c == '.':
		return p.parseNumber()
	case isCalcIdentStart(c):
		return p.parseIdent()
	default:
		return 0, fmt.Errorf("表达式包含无法识别的字符“%c”（位置 %d）", c, p.pos)
	}
}

func (p *calcParser) parseNumber() (float64, error) {
	start := p.pos
	for p.pos < len(p.src) && ((p.src[p.pos] >= '0' && p.src[p.pos] <= '9') || p.src[p.pos] == '.') {
		p.pos++
	}
	// 可选的十进制指数部分；后面没有数字就回退，让上层报错
	if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		save := p.pos
		p.pos++
		if p.pos < len(p.src) && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
			p.pos++
		}
		if p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
				p.pos++
			}
		} else {
			p.pos = save
		}
	}
	v, err := strconv.ParseFloat(p.src[start:p.pos], 64)
	if err != nil {
		return 0, fmt.Errorf("数字格式不正确：%s", p.src[start:p.pos])
	}
	return v, nil
}

func (p *calcParser) parseIdent() (float64, error) {
	start := p.pos
	for p.pos < len(p.src) && isCalcIdentPart(p.src[p.pos]) {
		p.pos++
	}
	name := p.src[start:p.pos]
	switch name {
	case "pi":
		return math.Pi, nil
	case "e":
		return math.E, nil
	}
	p.skipSpace()
	if p.pos >= len(p.src) || p.src[p.pos] != '(' {
		return 0, fmt.Errorf("“%s”不是支持的名称（可用常量：pi、e；函数要写成 name(x) 的形式）", name)
	}
	fn, ok := calcFuncs[name]
	if !ok {
		return 0, fmt.Errorf("不支持的函数“%s”（支持的函数：sin cos tan sqrt ln log exp abs round floor ceil）", name)
	}
	p.pos++ // 吃掉 '('
	arg, err := p.parseExpr()
	if err != nil {
		return 0, err
	}
	p.skipSpace()
	if p.pos >= len(p.src) || p.src[p.pos] != ')' {
		return 0, fmt.Errorf("括号不匹配")
	}
	p.pos++
	return fn(arg)
}

func isCalcIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isCalcIdentPart(c byte) bool {
	return isCalcIdentStart(c) || (c >= '0' && c <= '9')
}

// calcFuncs 白名单函数表，函数自己的参数校验错误也用中文。
var calcFuncs = map[string]func(float64) (float64, error){
	"sin": plainCalcFunc(math.Sin),
	"cos": plainCalcFunc(math.Cos),
	"tan": plainCalcFunc(math.Tan),
	"sqrt": func(v float64) (float64, error) {
		if v < 0 {
			return 0, fmt.Errorf("sqrt 的参数不能是负数")
		}
		return math.Sqrt(v), nil
	},
	"ln": func(v float64) (float64, error) {
		if v <= 0 {
			return 0, fmt.Errorf("ln 的参数必须是正数")
		}
		return math.Log(v), nil
	},
	"log": func(v float64) (float64, error) {
		if v <= 0 {
			return 0, fmt.Errorf("log 的参数必须是正数")
		}
		return math.Log10(v), nil
	},
	"exp":   plainCalcFunc(math.Exp),
	"abs":   plainCalcFunc(math.Abs),
	"round": plainCalcFunc(math.Round),
	"floor": plainCalcFunc(math.Floor),
	"ceil":  plainCalcFunc(math.Ceil),
}

func plainCalcFunc(f func(float64) float64) func(float64) (float64, error) {
	return func(v float64) (float64, error) { return f(v), nil }
}

// formatCalcNumber 格式化结果：整数直接输出，其他保留 12 位有效数字并去掉尾零，
// 掩掉浮点运算的噪声（例如 0.1+0.2 输出 0.3）。
func formatCalcNumber(v float64) string {
	if v == 0 {
		return "0"
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	return strconv.FormatFloat(v, 'g', 12, 64)
}
