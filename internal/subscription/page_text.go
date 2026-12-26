package subscription

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// pageText holds the words of the subscription page in one language.
type pageText struct {
	Lang string

	On, OnHint             string
	Expired, AskHint       string
	Quota, QuotaHint       string
	Disabled, DisabledHint string
	Empty, EmptyHint       string

	Until, NoEnd                       string
	Left, LeftOf, LeftNote, Measured   string
	Support, Website                   string
	Connect, ScanHint, CopyFromBrowser string
	Add, Get, PasteHint                string
	LinkTitle, LinkHint                string
	Others, OtherLinks, Connections    string
	Private                            string

	months []string
	units  [4]string
	comma  bool
}

var pageTexts = map[string]pageText{
	"en": {
		Lang: "en",
		On:   "Access is on", OnHint: "Add the subscription to an app and connect.",
		Expired: "Access has ended", AskHint: "Ask the person who gave you this link to extend it.",
		Quota: "The traffic limit is reached", QuotaHint: "Access returns by itself when older traffic is no longer counted. Or ask the person who gave you this link.",
		Disabled: "Access is turned off", DisabledHint: "This link no longer works. Ask the person who gave it to you.",
		Empty: "No connection is available now", EmptyHint: "Try again later, or ask the person who gave you this link.",
		Until: "Last day", NoEnd: "No end date",
		Left: "Traffic left", LeftOf: "%s of %s", LeftNote: "Counts the last 30 days.", Measured: "Measured on %s.",
		Support: "Get help", Website: "Open the website",
		Connect: "Connect a device", ScanHint: "Scan this code with a VPN app on another device.",
		CopyFromBrowser: "Copy the address of this page from the browser and add it to a VPN app as a subscription.",
		Add:             "Add", Get: "Install", PasteHint: "copy the link into the app",
		LinkTitle: "Subscription link", LinkHint: "For any other app: add this link as a subscription.",
		Others: "Apps for other devices", OtherLinks: "Links in other formats", Connections: "Connections in this subscription",
		Private: "This page and its link are only for you. Whoever has the link can use your access.",
		months:  strings.Fields("January February March April May June July August September October November December"),
		units:   [4]string{"MB", "GB", "TB", "PB"},
	},
	"ru": {
		Lang: "ru",
		On:   "Доступ включён", OnHint: "Добавьте подписку в приложение и подключитесь.",
		Expired: "Срок доступа закончился", AskHint: "Попросите продлить его того, кто дал вам эту ссылку.",
		Quota: "Трафик закончился", QuotaHint: "Доступ вернётся сам, когда старый трафик перестанет учитываться. Или напишите тому, кто дал вам эту ссылку.",
		Disabled: "Доступ отключён", DisabledHint: "Эта ссылка больше не работает. Напишите тому, кто вам её дал.",
		Empty: "Сейчас нет доступных подключений", EmptyHint: "Попробуйте позже или напишите тому, кто дал вам эту ссылку.",
		Until: "Последний день", NoEnd: "Без срока",
		Left: "Осталось трафика", LeftOf: "%s из %s", LeftNote: "Считается за последние 30 дней.", Measured: "Данные на %s.",
		Support: "Написать в поддержку", Website: "Открыть сайт",
		Connect: "Подключить устройство", ScanHint: "Отсканируйте код в VPN-приложении на другом устройстве.",
		CopyFromBrowser: "Скопируйте адрес этой страницы из браузера и добавьте его в VPN-приложение как подписку.",
		Add:             "Добавить", Get: "Установить", PasteHint: "скопируйте ссылку в приложение",
		LinkTitle: "Ссылка на подписку", LinkHint: "Для любого другого приложения: добавьте эту ссылку как подписку.",
		Others: "Приложения для других устройств", OtherLinks: "Ссылки в других форматах", Connections: "Подключения в этой подписке",
		Private: "Эта страница и ссылка только для вас. Любой, у кого есть ссылка, сможет пользоваться вашим доступом.",
		months:  strings.Fields("января февраля марта апреля мая июня июля августа сентября октября ноября декабря"),
		units:   [4]string{"МБ", "ГБ", "ТБ", "ПБ"},
		comma:   true,
	},
	"zh": {
		Lang: "zh-Hans",
		On:   "访问已开启", OnHint: "将订阅添加到应用，然后连接。",
		Expired: "访问已到期", AskHint: "请联系给你此链接的人续期。",
		Quota: "流量已用完", QuotaHint: "较早的流量不再计入后，访问会自动恢复。你也可以联系给你此链接的人。",
		Disabled: "访问已关闭", DisabledHint: "此链接已失效。请联系给你此链接的人。",
		Empty: "目前没有可用的连接", EmptyHint: "请稍后再试，或联系给你此链接的人。",
		Until: "有效期至", NoEnd: "无到期日",
		Left: "剩余流量", LeftOf: "%s / %s", LeftNote: "按最近 30 天计算。", Measured: "数据日期：%s。",
		Support: "联系支持", Website: "打开网站",
		Connect: "连接设备", ScanHint: "在另一台设备上用 VPN 应用扫描此二维码。",
		CopyFromBrowser: "从浏览器复制本页地址，并作为订阅添加到 VPN 应用。",
		Add:             "添加", Get: "安装", PasteHint: "将链接复制到应用",
		LinkTitle: "订阅链接", LinkHint: "其他应用：将此链接添加为订阅。",
		Others: "其他设备的应用", OtherLinks: "其他格式的链接", Connections: "此订阅中的连接",
		Private: "本页面和链接仅供你使用。任何拿到链接的人都能使用你的访问权限。",
		units:   [4]string{"MB", "GB", "TB", "PB"},
	},
}

// pageLanguage picks the language that the browser wants most, or English.
func pageLanguage(accept string) pageText {
	best, bestQ := "en", 0.0
	for i, part := range strings.Split(accept, ",") {
		if i == 20 {
			break
		}
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		q := 1.0
		if value, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				continue
			}
			q = parsed
		}
		language, _, _ := strings.Cut(strings.ToLower(tag), "-")
		if _, ok := pageTexts[language]; ok && q > bestQ {
			best, bestQ = language, q
		}
	}
	return pageTexts[best]
}

func (t pageText) date(day time.Time) string {
	if t.months == nil {
		return fmt.Sprintf("%d年%d月%d日", day.Year(), day.Month(), day.Day())
	}
	return fmt.Sprintf("%d %s %d", day.Day(), t.months[day.Month()-1], day.Year())
}

// bytes counts 1024 MB as 1 GB, as traffic limits do.
func (t pageText) bytes(n int64) string {
	value, unit := float64(n)/(1<<20), 0
	for value >= 1023.5 && unit < len(t.units)-1 {
		value, unit = value/1024, unit+1
	}
	precision := 0
	if value < 99.95 && unit > 0 {
		precision = 1
	}
	number := strconv.FormatFloat(value, 'f', precision, 64)
	number = strings.TrimSuffix(number, ".0")
	if t.comma {
		number = strings.Replace(number, ".", ",", 1)
	}
	return number + "\u00a0" + t.units[unit]
}
