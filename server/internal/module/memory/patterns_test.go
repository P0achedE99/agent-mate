package memory

import (
	"strings"
	"testing"
)

// TestAssessBlockBlocked 覆盖硬拦截模式表：每条规则至少一个正例。
// 正例全部要拦，且能报出规则名。
func TestAssessBlockBlocked(t *testing.T) {
	cases := []struct {
		name    string
		content string
		rule    string
	}{
		{"密码是", "我的密码是 abc123456，帮我存一下", "credential_value"},
		{"密码冒号", "密码：hunter2secret", "credential_value"},
		{"password 等号", "password = sup3rSecret!", "credential_value"},
		{"api key", "api key: sk-test-1234567890abcdef", "credential_value"},
		{"访问密钥", "我的访问密钥是 AKIAIOSFODNN7EXAMPLE", "credential_value"},
		{"token 词", "把 token eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9 记下来", "credential_value_plain"},
		{"sk 开头", "sk-abcdef1234567890abcdef", "sk_prefixed_key"},
		{"AWS key", "AKIAIOSFODNN7EXAMPLE", "cloud_key_prefix"},
		{"GitHub PAT", "ghp_0123456789abcdefghijklmnopqrstuvwxyz", "cloud_key_prefix"},
		{"阿里云", "LTAI5tABCDEfGhIjKlMnOpQr", "cloud_key_prefix"},
		{"JWT", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk", "jwt_token"},
		{"身份证", "我的身份证号是 11010119900307867X", "id_card_number"},
		{"身份证无文案", "11010119900307867X", "id_card_number"},
		{"身份证全角数字", "１１０１０１１９９００３０７８６７Ｘ", "id_card_number"},
		{"身份证15位旧证", "110101900307867", "id_card_number_15"},
		{"WiFi密码直连", "WiFi密码12345678", "credential_value_plain"},
		{"邮箱密码直连", "邮箱密码abc12345", "credential_value_plain"},
		{"密码就是", "密码就是abc12345", "credential_value"},
		{"密码设为", "密码设为 hunter22", "credential_value"},
		{"密码改成", "密码改成hunter22", "credential_value"},
		{"全角等号", "密码＝abc123", "credential_value"},
		{"箭头隔开", "密码 -> abc123", "credential_value"},
		{"宽箭头", "密码=>abc123", "credential_value"},
		{"短值", "支付密码是 1234", "credential_value"},
		{"含空格的口令", "密码是 abc def ghi", "credential_value"},
		{"银行卡分组", "4111 1111 1111 1111", "bank_card_number"},
		{"银行卡横线", "4222-0288-9899-1005", "bank_card_number"},
		{"银行卡点分隔", "6222.0212.3456.7890", "bank_card_number"},
		{"银行卡斜杠分隔", "4111/1111/1111/1111", "bank_card_number"},
		{"银行卡连续", "4111111111111111 这个号帮我记住", "bank_card_number"},
		{"银行卡14位", "30569309025904", "bank_card_number"},
		{"银行卡全角数字", "４１１１１１１１１１１１１１１１", "bank_card_number"},
		{"卡号关键词", "我的卡号是 4111111111111111", "credential_value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, blocked := AssessBlock(tc.content)
			if !blocked {
				t.Fatalf("应拦截：%s", tc.content)
			}
			if rule != tc.rule {
				t.Fatalf("规则名 = %s，期望 %s", rule, tc.rule)
			}
		})
	}
}

// TestAssessBlockAllowed 反例：普通内容一律不拦。
func TestAssessBlockAllowed(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"普通偏好", "回答先给结论再给细节"},
		{"含 password 词但无值", "用户说过 password 这个词的英文意思是密码"},
		{"普通长数字（订单号）", "订单号 202611270001 是上个月下的"},
		{"普通 15 位数字", "这个编号 123456789012345 不是卡号"},
		{"手机号不算硬拦截", "我的手机号 13812345678"},
		{"luhn 不通过且无分组", "1234567890123456 不是银行卡号"},
		{"sk 短串不算", "这个词 sk-1 太短了"},
		{"住址不算硬拦截", "我住在朝阳区望京街道"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rule, blocked := AssessBlock(tc.content); blocked {
				t.Fatalf("不应拦截（规则 %s）：%s", rule, tc.content)
			}
		})
	}
}

// TestAssessBlockKeywordBypassCorpus 对抗语料（P3）：补全后的关键词要拦住
// 常见的绕过写法——passcode、passphrase、pin、private key、私钥、恢复码、
// 助记词，以及全角变体。
func TestAssessBlockKeywordBypassCorpus(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"passcode 冒号", "passcode: 998877"},
		{"passcode 是", "my passcode 是 99887766"},
		{"passphrase 等号", "passphrase = correct horse battery staple"},
		{"全角冒号的 passphrase", "passphrase：heal solving vaguely"},
		{"pin 冒号", "pin: 4821"},
		{"pin 是", "取款 pin 是 4821"},
		{"PIN 大写", "PIN: 482133"},
		{"pincode 连写", "我的 pincode 482133"},
		{"private key 冒号", "private key: MIIEpAIBAAKCAQEA"},
		{"私钥", "我的私钥是 MIIEpAIBAAKCAQEA1234"},
		{"私钥冒号", "私钥：MIIEpAIBAAKCAQEA1234"},
		{"恢复码", "恢复码是 4321-8765-abcd-ef01"},
		{"recovery code", "recovery code: 4321-8765-abcd-ef01"},
		{"助记词", "助记词是 shadow loud balcony define"},
		{"seed phrase", "seed phrase: shadow loud balcony"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, blocked := AssessBlock(tc.content); !blocked {
				t.Fatalf("应拦截：%s", tc.content)
			}
		})
	}
}

// TestAssessBlockKeywordBypassNegatives 对抗语料的反例：含关键词字样但
// 不是「关键词+值」的普通内容不拦（误拦会把用户正经说的话拦掉）。
func TestAssessBlockKeywordBypassNegatives(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"pinned 不是 pin", "把 pinned 的事做完"},
		{"passcode 词无值", "系统提示 passcode 输错三次会锁定"},
		{"助记词词无值", "助记词要抄在纸上收好"},
		{"私钥词无值", "私钥绝对不能发给任何人"},
		{"恢复码词无值", "两步验证的恢复码要抄在纸上收好"},
		{"普通四位数", "上周的会议纪要在 4821 号文件里"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rule, blocked := AssessBlock(tc.content); blocked {
				t.Fatalf("不应拦截（规则 %s）：%s", rule, tc.content)
			}
		})
	}
}

// TestAssessSensitive 手机号与详细住址的敏感识别。
func TestAssessSensitive(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{"手机号", "联系方式 13912345678，明天找我", true},
		{"详细住址", "我住在北京市海淀区中关村大街 27 号", true},
		{"门牌单元", "家在 3 号楼 2 单元 501 室", true},
		{"普通城市", "我住在上海", false},
		{"普通偏好", "喜欢简洁的回答", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AssessSensitive(tc.content); got != tc.want {
				t.Fatalf("AssessSensitive(%q) = %v，期望 %v", tc.content, got, tc.want)
			}
		})
	}
}

// TestExplicitConfirmed 双重确认：关键词必须出现在用户消息里，否定式
// 不算，敏感候选要求关键词与依据同句（P1-A1）。
func TestExplicitConfirmed(t *testing.T) {
	if !ExplicitConfirmed("在学日语", "请记住我在学日语", false) {
		t.Fatal("消息含「记住」应确认")
	}
	if !ExplicitConfirmed("在学日语", "别忘了我在学日语这件事", false) {
		t.Fatal("消息含「别忘了」应确认")
	}
	if !ExplicitConfirmed("learning Go", "remember that I am learning Go", false) {
		t.Fatal("英文 remember 应确认（大小写不敏感）")
	}
	if ExplicitConfirmed("在学日语", "我最近在学日语", false) {
		t.Fatal("无明确关键词不应确认")
	}
	// 关键词只出现在依据里（模型编造依据）：不确认
	if ExplicitConfirmed("请记住我在学日语", "我最近在学日语", false) {
		t.Fatal("关键词只在依据里不应确认")
	}
	// 否定式：不是要求保存
	if ExplicitConfirmed("在学日语", "这个你不用记住，在学日语而已", false) {
		t.Fatal("否定式不应确认")
	}
	// 依据不是用户消息的子串：不确认
	if ExplicitConfirmed("在学日语和法语", "请记住我在学日语", false) {
		t.Fatal("依据不是消息子串不应确认")
	}
	// 敏感候选要求同句：「记住」在前一句、病情在后一句 → 不确认
	if ExplicitConfirmed("我有过敏性鼻炎", "请记住我叫小明。我有过敏性鼻炎", true) {
		t.Fatal("敏感候选跨句不应确认")
	}
	if !ExplicitConfirmed("我有过敏性鼻炎", "请记住我有过敏性鼻炎", true) {
		t.Fatal("敏感候选同句应确认")
	}
}

// TestContentHash 归一化：空白与大小写差异不改变哈希。
func TestContentHash(t *testing.T) {
	a := ContentHash("在学日语，每天背 20 个单词")
	b := ContentHash("在学日语，每天背 20 个单词 ")  // 尾随空格
	c := ContentHash("在学  日语，每天背 20 个单词") // 多个空格
	d := ContentHash("在学英语，每天背 20 个单词")
	if a != b || a != c {
		t.Fatalf("空白差异应归一化：%s %s %s", a, b, c)
	}
	if a == d {
		t.Fatal("内容不同哈希应不同")
	}
	if len(a) != 64 || strings.ToLower(a) != a {
		t.Fatalf("应为 64 位小写十六进制：%s", a)
	}
}
