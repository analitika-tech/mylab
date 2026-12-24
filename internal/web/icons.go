package web

import (
	"context"
	"embed"
	"fmt"
	"html"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/a-h/templ"
)

// iconFiles are Carbon's icons (Apache 2.0,
// static/vendor/carbon-icons-LICENSE.txt), which vendor.sh copies and
// changes: see docs/GUIDE.md.
//
//go:embed icons/*.svg
var iconFiles embed.FS

// iconName names an icon by its file in icons/, which is Carbon's name for
// it. vendor.sh lists the same icons, and a test checks that each name has
// its file.
type iconName string

// The icons, by what they show. docs/GUIDE.md says where each is used.
const (
	iconAPIKey            iconName = "api--key"
	iconBareMetalServer   iconName = "bare-metal-server"
	iconBook              iconName = "book"
	iconBranch            iconName = "branch"
	iconCheckmark         iconName = "checkmark"
	iconCheckmarkFilled   iconName = "checkmark--filled"
	iconClose             iconName = "close"
	iconChevronDown       iconName = "chevron--down"
	iconChevronSort       iconName = "chevron--sort"
	iconColorPalette      iconName = "color-palette"
	iconContainerRegistry iconName = "container-registry"
	iconCopy              iconName = "copy"
	iconDashboard         iconName = "dashboard"
	iconEdgeNode          iconName = "edge-node"
	iconErrorFilled       iconName = "error--filled"
	iconFolders           iconName = "folders"
	iconGroup             iconName = "group"
	iconInformationFilled iconName = "information--filled"
	iconLaunch            iconName = "launch"
	iconLayers            iconName = "layers"
	iconNetwork4          iconName = "network--4"
	iconNotebook          iconName = "notebook"
	iconParameter         iconName = "parameter"
	iconPassword          iconName = "password"
	iconPendingFilled     iconName = "pending--filled"
	iconRecentlyViewed    iconName = "recently-viewed"
	iconReport            iconName = "report"
	iconRun               iconName = "run"
	iconScript            iconName = "script"
	iconSettings          iconName = "settings"
	iconSubtractAlt       iconName = "subtract--alt"
	iconTerminal          iconName = "terminal"
	iconUserAvatar        iconName = "user--avatar"
	iconUserFollow        iconName = "user--follow"
	iconUserMultiple      iconName = "user--multiple"
	iconUserRole          iconName = "user--role"
	iconWarningAltFilled  iconName = "warning--alt--filled"
	iconWarningFilled     iconName = "warning--filled"
	iconWebhook           iconName = "webhook"
)

// iconNames are all the icons, in the order of the constants.
var iconNames = []iconName{
	iconAPIKey,
	iconBareMetalServer,
	iconBook,
	iconBranch,
	iconCheckmark,
	iconCheckmarkFilled,
	iconClose,
	iconChevronDown,
	iconChevronSort,
	iconColorPalette,
	iconContainerRegistry,
	iconCopy,
	iconDashboard,
	iconEdgeNode,
	iconErrorFilled,
	iconFolders,
	iconGroup,
	iconInformationFilled,
	iconLaunch,
	iconLayers,
	iconNetwork4,
	iconNotebook,
	iconParameter,
	iconPassword,
	iconPendingFilled,
	iconRecentlyViewed,
	iconReport,
	iconRun,
	iconScript,
	iconSettings,
	iconSubtractAlt,
	iconTerminal,
	iconUserAvatar,
	iconUserFollow,
	iconUserMultiple,
	iconUserRole,
	iconWarningAltFilled,
	iconWarningFilled,
	iconWebhook,
}

// svgIcon is an icon's viewBox and paths, which the icon component wraps in
// an svg element of its own.
type svgIcon struct {
	viewBox, paths string
}

// svgFile matches the file of an icon: Carbon's svg element, with nothing
// but shapes inside, paths and circles, which vendor.sh leaves on one line.
var svgFile = regexp.MustCompile(`^<svg xmlns="http://www\.w3\.org/2000/svg" viewBox="(0 0 \d+ \d+)">((?:<(?:path|circle) [^<>]*/>)+)</svg>$`)

// icons are the icons of iconFiles, by name. A file that doesn't match
// svgFile is left out, so that the icon component fails; a test checks that
// none is.
var icons = func() map[iconName]svgIcon {
	m := make(map[iconName]svgIcon)
	files, _ := fs.Glob(iconFiles, "icons/*.svg") // the pattern is valid
	for _, f := range files {
		b, err := iconFiles.ReadFile(f)
		if err != nil {
			continue
		}
		if s := svgFile.FindSubmatch(b); s != nil {
			name := strings.TrimSuffix(path.Base(f), ".svg")
			m[iconName(name)] = svgIcon{viewBox: string(s[1]), paths: string(s[2])}
		}
	}
	return m
}()

// icon draws the icon name. class sizes and colors it, such as "size-4
// text-danger": icons fill with the text color. Icons are decorative, so
// screen readers skip them, and the text beside each says what it means.
// Rendering an icon that isn't in icons/ fails.
func icon(name iconName, class string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		svg, ok := icons[name]
		if !ok {
			return fmt.Errorf("web: no icon %q", name)
		}
		_, err := fmt.Fprintf(w,
			`<svg xmlns="http://www.w3.org/2000/svg" viewBox="%s" class="%s" aria-hidden="true" focusable="false">%s</svg>`,
			svg.viewBox, html.EscapeString(class), svg.paths)
		return err
	})
}
