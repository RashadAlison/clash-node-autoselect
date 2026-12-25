package policy

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Accept assigned flag pairs only. The long tail need not be accepted as
// free-standing text: e.g. AI, TV and TO are common non-geographic labels.
const flagCodes = " AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ " +
	"BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ " +
	"CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ " +
	"EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY " +
	"HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ " +
	"LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ " +
	"NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW " +
	"SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ " +
	"UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW "

// One region per row. Latin words are matched whole, including common city
// and airport labels. Concatenated names also match spaces, '-' and '_'.
const regionLabels = `
US 美国 美國 美利坚 美利堅 USA U_S_A United_States America 美东 美東 美西 洛杉矶 洛杉磯 洛杉机 Los_Angeles LAX 纽约 紐約 New_York NY NYC JFK EWR 西雅图 西雅圖 Seattle SEA 芝加哥 Chicago CHI ORD 达拉斯 達拉斯 Dallas DFW 圣何塞 聖何塞 San_Jose SJC 旧金山 舊金山 三藩市 San_Francisco SF SFO 拉斯维加斯 拉斯維加斯 Las_Vegas 迈阿密 邁阿密 Miami MIA 凤凰城 鳳凰城 Phoenix PHX 亚特兰大 亞特蘭大 Atlanta ATL 波士顿 波士頓 Boston BOS 华盛顿 華盛頓 Washington IAD Ashburn 阿什本 丹佛 Denver 休斯顿 休士頓 Houston IAH 加州 California Silicon_Valley 硅谷 矽谷 波特兰 波特蘭 Portland PDX 圣迭戈 聖地牙哥 San_Diego 盐湖城 鹽湖城 Salt_Lake_City SLC 夏威夷 Hawaii Honolulu
CA 加拿大 Canada 多伦多 多倫多 Toronto YYZ 温哥华 溫哥華 Vancouver YVR 蒙特利尔 蒙特婁 Montreal
MX 墨西哥 Mexico
BR 巴西 Brazil Brasil 圣保罗 聖保羅 São_Paulo Sao_Paulo
AR 阿根廷 Argentina
CL 智利 Chile
CO 哥伦比亚 哥倫比亞 Colombia
PE 秘鲁 秘魯 Peru
GB UK 英国 英國 英格兰 英格蘭 United_Kingdom Great_Britain Britain England 伦敦 倫敦 London LHR 曼彻斯特 Manchester
IE 爱尔兰 愛爾蘭 Ireland 都柏林 Dublin
DE 德国 德國 Germany Deutschland 法兰克福 法蘭克福 Frankfurt FRA 柏林 Berlin 慕尼黑 Munich
FR 法国 法國 France 巴黎 Paris
NL 荷兰 荷蘭 Netherlands Holland 阿姆斯特丹 Amsterdam AMS
BE 比利时 比利時 Belgium Brussels
LU 卢森堡 盧森堡 Luxembourg
CH 瑞士 Switzerland 苏黎世 蘇黎世 Zurich Zürich
AT 奥地利 奧地利 Austria 维也纳 維也納 Vienna
IT 意大利 義大利 Italy Italia 米兰 米蘭 Milan 罗马 羅馬 Rome
ES 西班牙 Spain España 马德里 馬德里 Madrid 巴塞罗那 Barcelona
PT 葡萄牙 Portugal 里斯本 Lisbon
SE 瑞典 Sweden 斯德哥尔摩 Stockholm
NO 挪威 Norway 奥斯陆 Oslo
FI 芬兰 芬蘭 Finland 赫尔辛基 赫爾辛基 Helsinki
DK 丹麦 丹麥 Denmark 哥本哈根 Copenhagen
IS 冰岛 冰島 Iceland
PL 波兰 波蘭 Poland 华沙 華沙 Warsaw
CZ 捷克 Czechia Czech_Republic 布拉格 Prague
SK 斯洛伐克 Slovakia
HU 匈牙利 Hungary Budapest
RO 罗马尼亚 羅馬尼亞 Romania Bucharest
BG 保加利亚 保加利亞 Bulgaria
GR 希腊 希臘 Greece Athens
EE 爱沙尼亚 愛沙尼亞 Estonia
LV 拉脱维亚 拉脫維亞 Latvia
LT 立陶宛 Lithuania
UA 乌克兰 烏克蘭 Ukraine Kyiv
BY 白俄罗斯 白俄羅斯 Belarus
RU 俄罗斯 俄羅斯 俄国 俄國 Russia RUS 莫斯科 Moscow 圣彼得堡 聖彼得堡
MD 摩尔多瓦 摩爾多瓦 Moldova
RS 塞尔维亚 塞爾維亞 Serbia
HR 克罗地亚 克羅埃西亞 Croatia
SI 斯洛文尼亚 斯洛維尼亞 Slovenia
TR 土耳其 Turkey Türkiye 伊斯坦布尔 伊斯坦堡 Istanbul
CY 塞浦路斯 賽普勒斯 Cyprus
AL 阿尔巴尼亚 阿爾巴尼亞 Albania
BA 波黑 波斯尼亚 Bosnia
MT 马耳他 馬爾他 Malta
MK 北马其顿 北馬其頓 North_Macedonia
ME 黑山 蒙特內哥羅 Montenegro
GE 格鲁吉亚 喬治亞 Georgia
AM 亚美尼亚 亞美尼亞 Armenia
AZ 阿塞拜疆 亞塞拜然 Azerbaijan
KZ 哈萨克斯坦 哈薩克 Kazakhstan
UZ 乌兹别克斯坦 烏茲別克 Uzbekistan
KG 吉尔吉斯斯坦 吉爾吉斯 Kyrgyzstan
IL 以色列 Israel 特拉维夫 Tel_Aviv
AE 阿联酋 阿聯酋 阿拉伯联合酋长国 UAE United_Arab_Emirates 迪拜 杜拜 Dubai
SA 沙特 沙烏地阿拉伯 Saudi_Arabia 利雅得 Riyadh
QA 卡塔尔 卡達 Qatar
BH 巴林 Bahrain
KW 科威特 Kuwait
OM 阿曼 Oman
IR 伊朗 Iran
IQ 伊拉克 Iraq
JO 约旦 約旦 Jordan
EG 埃及 Egypt 开罗 Cairo
MA 摩洛哥 Morocco
DZ 阿尔及利亚 阿爾及利亞 Algeria
ZA 南非 South_Africa 约翰内斯堡 Johannesburg
NG 尼日利亚 奈及利亞 Nigeria
KE 肯尼亚 肯亞 Kenya
MU 毛里求斯 模里西斯 Mauritius
IN 印度 India 孟买 孟買 Mumbai 新德里 New_Delhi 班加罗尔 Bangalore
PK 巴基斯坦 Pakistan
BD 孟加拉 Bangladesh
LK 斯里兰卡 斯里蘭卡 Sri_Lanka
NP 尼泊尔 尼泊爾 Nepal
TH 泰国 泰國 Thailand 曼谷 Bangkok BKK
VN 越南 Vietnam 河内 河內 Hanoi 胡志明 Ho_Chi_Minh
MY 马来西亚 馬來西亞 大马 大馬 Malaysia 吉隆坡 Kuala_Lumpur
SG 新加坡 狮城 獅城 Singapore SGP
ID 印度尼西亚 印度尼西亞 印尼 Indonesia 雅加达 雅加達 Jakarta
PH 菲律宾 菲律賓 Philippines 马尼拉 馬尼拉 Manila
KH 柬埔寨 Cambodia 金边 金邊 Phnom_Penh
LA 老挝 老撾 寮國 Laos
MM 缅甸 緬甸 Myanmar Burma
BN 文莱 汶萊 Brunei
JP 日本 Japan JPN 东京 東京 Tokyo 大阪 Osaka 福冈 福岡 Fukuoka 名古屋 Nagoya
KP 朝鲜 朝鮮 北韓 北韩 North_Korea
KR 韩国 韓國 南韩 南韓 Korea South_Korea KOR 首尔 首爾 Seoul 仁川 Incheon 釜山 Busan
TW 台湾 台灣 臺灣 中国台湾 中國台灣 中國臺灣 Taiwan TWN 台北 臺北 Taipei 台中 臺中 Taichung 高雄 Kaohsiung
HK 香港 中国香港 中國香港 Hong_Kong HKG
MO 澳门 澳門 中国澳门 中國澳門 Macau Macao
CN 中国 中國 大陆 大陸 China 北京 Beijing 上海 Shanghai 深圳 Shenzhen 广州 廣州 Guangzhou
MN 蒙古 Mongolia
AU 澳大利亚 澳大利亞 澳洲 Australia 悉尼 雪梨 Sydney SYD 墨尔本 墨爾本 Melbourne 珀斯 Perth
NZ 新西兰 紐西蘭 New_Zealand 奥克兰 奧克蘭 Auckland
`

var regionWords = regexp.MustCompile(`\p{Latin}+|\p{Han}`)
var regionByLabel, hanPrefixes = func() (map[string]string, map[string][]string) {
	labels := map[string]string{}
	han := map[string][]string{}
	for line := range strings.Lines(strings.TrimSpace(regionLabels)) {
		fields := strings.Fields(line)
		for _, label := range fields {
			key := strings.ToUpper(label)
			labels[key] = fields[0]
			labels[strings.ReplaceAll(key, "_", "")] = fields[0]
			if r, _ := utf8.DecodeRuneInString(label); unicode.Is(unicode.Han, r) {
				han[string(r)] = append(han[string(r)], label)
			}
		}
	}
	return labels, han
}()

// Region returns the destination code inferred from a node label, or "".
// An explicit flag takes precedence over a provider prefix or transit city.
func Region(name string) string {
	var first rune
	for _, r := range name {
		if r < '🇦' || r > '🇿' {
			first = 0
		} else if first == 0 {
			first = r
		} else {
			code := string([]rune{first - '🇦' + 'A', r - '🇦' + 'A'})
			if strings.Contains(flagCodes, " "+code+" ") {
				return code
			}
			first = 0
		}
	}
	var fallback string
	words := regionWords.FindAllStringIndex(name, -1)
	for i, span := range words {
		start, end := span[0], span[1]
		key := strings.ToUpper(name[start:end])
		// Prefer the longest Chinese place name (e.g. 印度尼西亚 over 印度).
		if labels := hanPrefixes[key]; labels != nil {
			for _, label := range labels {
				if len(label) > len(key) && strings.HasPrefix(name[start:], label) {
					key = label
				}
			}
			if code := regionByLabel[key]; code != "" {
				return code
			}
			continue
		}
		phrase := key
		for j := i + 1; j < len(words) && j <= i+2; j++ {
			next := words[j]
			if strings.Trim(name[words[j-1][1]:next[0]], " .-_") != "" {
				break
			}
			phrase += "_" + strings.ToUpper(name[next[0]:next[1]])
			if code := regionByLabel[phrase]; code != "" {
				return code
			}
		}
		code := regionByLabel[key]
		if code == "" {
			continue
		}
		if len(key) > 2 {
			return code
		}
		// CN2 is a transit network. LA may mean either a US city or Laos.
		if key == "CN" && end < len(name) && name[end] == '2' && (end+1 == len(name) || name[end+1] < '0' || name[end+1] > '9') {
			continue
		}
		if key == "LA" || (start > 0 && name[start-1] >= '0' && name[start-1] <= '9') {
			continue
		}
		// Bare short words and traffic units often describe the subscription.
		if key == "GB" || strings.Contains(" AM AT BE BY ID IN IS IT ME MY NO ", " "+key+" ") && strings.TrimSpace(name) != key {
			suffix := strings.TrimLeft(name[end:], "-_")
			if suffix == "" || suffix[0] < '0' || suffix[0] > '9' {
				continue
			}
		}
		if fallback == "" {
			fallback = code
		}
	}
	return fallback
}
