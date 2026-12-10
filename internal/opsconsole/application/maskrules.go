package application

import "strings"

// 个人信息的字段名规则（ADR-0033 决策 7）。列在代码里；没列的字段按原样显示，这是限制，不是疏忽（决策 7 的「限制」）。
//
// 规则分两种：
//  1. 点名的（从两份承运商规格和替身里列出来的）：某个祖先键之下的一组字段，或者在哪里出现都算的几个字段；
//  2. 通用的：字段名拆成词（驼峰、下划线、连字符、点、方括号都是分隔），词与词的搭配合乎下面的条件才算。
//     故意不用「名字里含这个子串」：tel 会抓到 telemetry、hotel；name 会抓到 filename、hostname、ProductName、DeclaredNameEn、cName。
//     每条通用规则排除了什么，写在它旁边。

// 命中之后怎么显示（见 mask.go 的 display）。
type class int

const (
	classNone class = iota
	classPhone
	classEmail
	classPerson  // 姓名：第 1 个字符
	classAddress // 地址：省或国家那一级，后面 ****
	classOther   // 别的命中的字符串：头尾各 1 个字符
	classHidden  // 命中的数字（不是电话）：整个遮
)

// 点名的：祖先键（不分大小写，在路径上任何一层都算）下面的这些字段。
var namedUnder = map[string]map[string]class{
	// 万邦 parcel_body 的 ShippingAddress
	"shippingaddress": setOf(classOther, "company", "street1", "street2", "street3", "city", "province", "postcode", "taxid").
		with(classPerson, "contacter").with(classPhone, "tel").with(classEmail, "email"),
	// 顺丰 order_body 的 receiverInfo、senderInfo
	"receiverinfo": sfFields(),
	"senderinfo":   sfFields(),
}

func sfFields() map[string]class {
	return setOf(classOther, "company", "postcode", "regionfirst", "regionsecond", "regionthird").
		with(classAddress, "address").with(classPerson, "contact").with(classEmail, "email").with(classPhone, "phoneno", "telno")
}

// 点名的：在哪里出现都算。Notes 是万邦的备注，SalesUrl 在 ItemDetails[] 里，apiUsername 是顺丰的账号名。
var namedAnywhere = map[string]class{"notes": classOther, "salesurl": classOther, "apiusername": classOther}

type fieldSet map[string]class

func setOf(c class, names ...string) fieldSet {
	s := fieldSet{}
	return s.with(c, names...)
}
func (s fieldSet) with(c class, names ...string) fieldSet {
	for _, n := range names {
		s[n] = c
	}
	return s
}

// 通用规则用的词表。词是字段名拆开之后的小写片段。
var (
	phoneWords   = set("phone", "tel", "telephone", "mobile", "cellphone")
	phoneTail    = set("no", "number", "num", "ext", "1", "2", "3")
	emailWords   = set("email", "mail")
	addressTail  = set("line", "detail", "details", "info", "text", "full", "1", "2", "3")
	contactTail  = set("name", "person", "info", "no", "number", "1", "2", "3")
	companyTail  = set("name", "no", "number", "code")
	personNameOK = set("first", "last", "full", "given", "sur", "family", "middle", "recipient", "receiver", "sender", "contact",
		"customer", "buyer", "consignee", "shipper", "user", "owner", "holder", "real", "nick")
)

func set(words ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range words {
		m[w] = true
	}
	return m
}

// words 把字段名拆成小写的词：非字母数字是分隔，小写后面接大写是分隔，连续大写与后面的小写之间是分隔（USCCNo → uscc no），
// 字母与数字之间是分隔（Street1 → street 1）。
func words(key string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(key)
	for i, r := range rs {
		isLetter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		isDigit := r >= '0' && r <= '9'
		if !isLetter && !isDigit {
			flush()
			continue
		}
		if i > 0 && len(cur) > 0 {
			p := rs[i-1]
			pLower, pUpper, pDigit := p >= 'a' && p <= 'z', p >= 'A' && p <= 'Z', p >= '0' && p <= '9'
			rUpper := r >= 'A' && r <= 'Z'
			switch {
			case pLower && rUpper, pDigit != isDigit:
				flush()
			case pUpper && rUpper && i+1 < len(rs) && rs[i+1] >= 'a' && rs[i+1] <= 'z':
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

// allIn：ws 里的每个词都在 ok 里，或者是数字。
func allIn(ws []string, ok map[string]bool) bool {
	for _, w := range ws {
		if !ok[w] && !isDigits(w) {
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// generic 是通用规则：这个字段名本身算不算个人信息。
//
//	电话：phone tel telephone mobile 之一，后面只能跟 no number ext 或数字（Tel、telNo、phoneNo、mobile_number）。
//	      排除 telemetry、hotel、smartphone（它们是一个词，不等于 tel/phone）、phoneType、phoneVerified（后面跟的不是号码的词）。
//	邮箱：email 或 mail 这个词（Email、e_mail、emailAddress）。
//	地址：address 这个词，后面只能跟 line detail info text full 或数字（address、addressLine1、ipAddress）。排除 addressType、addressId、addressCount。
//	联系人：contact contacter contacts，后面只能跟 name person info no number 或数字（Contacter、contact、contactName）。排除 contactId、contactPreference。
//	公司：最后一个词是 company，或 company 后面跟 name no number code（Company、companyName、ProductionOrSalesCompany）。排除 companyId。
//	邮编：postcode postalcode zipcode zip 之一（拆开的 post code 也算）。
//	证件：idcard、id card、passport 这样的词连起来。
//	姓名：人称词 + name（firstName、recipient_name、fullName、userName）。排除 filename、hostname、ProductName、DeclaredNameEn、cName、
//	      operationName、typeName：前面不是人称词；也排除单独一个 name：顺丰 parcelInfoList[].name 是商品名。单独的 name 出现在被遮的容器里
//	      （contact、recipient、ProductionOrSalesCompany……）时跟着整个容器遮。
func generic(key string) class {
	ws := words(key)
	if len(ws) == 0 {
		return classNone
	}
	for i, w := range ws { // phones、emails、addresses、contacts：复数的数组名
		switch w {
		case "phones", "emails", "mobiles", "tels", "contacts":
			ws[i] = strings.TrimSuffix(w, "s")
		case "addresses":
			ws[i] = "address"
		}
	}
	joined := strings.Join(ws, "")
	for i, w := range ws {
		switch {
		case phoneWords[w] && allIn(ws[i+1:], phoneTail):
			return classPhone
		case emailWords[w]:
			return classEmail
		case w == "address" && allIn(ws[i+1:], addressTail):
			return classAddress
		}
	}
	if len(ws) >= 1 && ws[len(ws)-1] != "" {
		if contactFamily(ws) {
			return classPerson
		}
		if companyKey(ws) {
			return classOther
		}
	}
	if strings.Contains(joined, "postcode") || strings.Contains(joined, "postalcode") || strings.Contains(joined, "zipcode") || ws[len(ws)-1] == "zip" ||
		strings.Contains(joined, "idcard") || strings.Contains(joined, "passport") {
		return classOther
	}
	if ws[len(ws)-1] == "name" && len(ws) >= 2 && personNameOK[ws[len(ws)-2]] {
		return classPerson
	}
	if len(ws) == 1 && (ws[0] == "username" || ws[0] == "fullname" || ws[0] == "firstname" || ws[0] == "lastname" || ws[0] == "surname") {
		return classPerson
	}
	return classNone
}

func contactFamily(ws []string) bool {
	for i, w := range ws {
		if (w == "contact" || w == "contacter" || w == "contacts") && allIn(ws[i+1:], contactTail) {
			return true
		}
	}
	return false
}

func companyKey(ws []string) bool {
	n := len(ws)
	if ws[n-1] == "company" {
		return true
	}
	return n >= 2 && ws[n-2] == "company" && companyTail[ws[n-1]]
}

// classify：key 在 ancestors（外层的键，从外到里，不分大小写）之下算不算个人信息，算的话按哪一种显示。
func classify(key string, ancestors []string) class {
	lower := make([]string, len(ancestors))
	for i, a := range ancestors {
		lower[i] = strings.ToLower(a)
	}
	return classifyLower(key, strings.ToLower(key), lower)
}

// classifyLower 与 classify 一样，祖先与键的小写由调用的人给（扫描器在每个容器上只算一次）。
func classifyLower(key, k string, lowerAncestors []string) class {
	if c, ok := namedAnywhere[k]; ok {
		return c
	}
	for _, a := range lowerAncestors {
		if fields, ok := namedUnder[a]; ok {
			if c, ok := fields[k]; ok {
				return c
			}
		}
	}
	return generic(key)
}
