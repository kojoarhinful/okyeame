module okyeame

go 1.22

require (
	fyne.io/systray v1.11.0
	github.com/jezek/xgb v1.1.1
)

require (
	github.com/godbus/dbus/v5 v5.1.0 // indirect
	golang.org/x/sys v0.15.0 // indirect
)

replace (
	fyne.io/systray => github.com/fyne-io/systray v1.11.0
	golang.org/x/sys => github.com/golang/sys v0.15.0
)
