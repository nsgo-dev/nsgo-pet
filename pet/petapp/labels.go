package petapp

import (
	"strings"

	"github.com/nsgo-dev/nsgo/core"
)

// Labels are the words the app shows, for an app in another language to bring its own.
type Labels struct {
	Settings, Quit string
	// Pets and General are the settings' pages.
	Pets, General string
	// CheckForUpdates is the setting and Check its button.
	CheckForUpdates, Check string
}

// Chinese and English are the languages the package brings.
var (
	Chinese = Labels{Settings: "设置", Quit: "退出", Pets: "宠物", General: "通用", CheckForUpdates: "检查更新", Check: "检查"}
	English = Labels{Settings: "Settings", Quit: "Quit", Pets: "Pets", General: "General", CheckForUpdates: "Check for updates", Check: "Check"}
)

// systemLabels are the labels in the system's language, English for one the package lacks.
func systemLabels(cx *core.Scope) Labels {
	if strings.HasPrefix(cx.Env().Locale(), "zh") {
		return Chinese
	}
	return English
}
