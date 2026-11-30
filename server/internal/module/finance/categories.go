package finance

// 固定分类清单（契约 fragments/finance.yaml 逐项列出）。键与分类中文名
// 分别用于接口输出与预算告警标题展示。
const (
	CategoryFood          = "food"
	CategoryTransport     = "transport"
	CategoryShopping      = "shopping"
	CategoryHousing       = "housing"
	CategoryEntertainment = "entertainment"
	CategoryMedical       = "medical"
	CategoryEducation     = "education"
	CategorySocial        = "social"
	CategorySalary        = "salary"
	CategoryBonus         = "bonus"
	CategoryInvestment    = "investment"
	// CategoryOther 是两个方向共有的兜底分类，也是省略分类时的默认值。
	CategoryOther = "other"
)

// expenseCategories / incomeCategories 是方向各自的合法分类键；
// categoryLabels 供告警标题与错误信息展示中文名。
var (
	expenseCategories = []string{
		CategoryFood, CategoryTransport, CategoryShopping, CategoryHousing,
		CategoryEntertainment, CategoryMedical, CategoryEducation, CategorySocial, CategoryOther,
	}
	incomeCategories = []string{CategorySalary, CategoryBonus, CategoryInvestment, CategoryOther}
	categoryLabels   = map[string]string{
		CategoryFood:          "餐饮",
		CategoryTransport:     "交通",
		CategoryShopping:      "购物",
		CategoryHousing:       "居住",
		CategoryEntertainment: "娱乐",
		CategoryMedical:       "医疗",
		CategoryEducation:     "教育",
		CategorySocial:        "人情",
		CategorySalary:        "工资",
		CategoryBonus:         "奖金",
		CategoryInvestment:    "理财",
		CategoryOther:         "其他",
	}
)

// isValidCategory 判断分类是否属于该方向的固定清单；省略的分类已在调用前
// 落成 other，这里不处理空串。
func isValidCategory(direction, category string) bool {
	for _, c := range categoriesOf(direction) {
		if c == category {
			return true
		}
	}
	return false
}

// categoriesOf 返回方向对应的分类清单；方向未知时返回 nil，
// isValidCategory 对未知方向一律判不合法（防御式，不猜默认）。
func categoriesOf(direction string) []string {
	switch direction {
	case DirectionIncome:
		return incomeCategories
	case DirectionExpense:
		return expenseCategories
	default:
		return nil
	}
}

// categoryLabel 返回分类中文名，未知分类原样返回（兜底展示不空转）。
func categoryLabel(category string) string {
	if label, ok := categoryLabels[category]; ok {
		return label
	}
	return category
}

// CategoryLabel 是 categoryLabel 的导出形式：对话工具的结果文本要展示分类
// 中文名，网关适配器（registry 包）经它取标签，避免在对话侧再抄一份分类表。
func CategoryLabel(category string) string { return categoryLabel(category) }
