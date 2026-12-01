// burnrate for KDE Plasma 6: one item per tool, as `burnrate --menubar` lists them.
// `burnrate install` writes this file with @BIN@ set to the burnrate binary.
import QtQuick
import QtQuick.Layouts
import org.kde.plasma.plasmoid
import org.kde.plasma.components as PlasmaComponents
import org.kde.plasma.plasma5support as P5Support
import org.kde.kirigami as Kirigami

PlasmoidItem {
    id: root

    readonly property string command: "'@BIN@' --menubar"
    property var items: []
    property string error: ""

    preferredRepresentation: compactRepresentation
    toolTipMainText: "burnrate"
    toolTipSubText: error !== "" ? error : tooltipText()
    toolTipTextFormat: Text.RichText

    function levelColor(level) {
        switch (level) {
        case "warn": return Kirigami.Theme.neutralTextColor
        case "crit": return Kirigami.Theme.negativeTextColor
        case "stale": return Kirigami.Theme.disabledTextColor
        default: return Kirigami.Theme.positiveTextColor
        }
    }

    function htmlEscape(s) {
        return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
    }

    function tooltipText() {
        if (items.length === 0) {
            return "No tools used yet."
        }
        return items.map(it => "<pre>" + it.lines.map(l => l === "---" ? "" : htmlEscape(l)).join("\n") + "</pre>").join("")
    }

    function refresh() {
        exec.connectSource(command)
    }

    P5Support.DataSource {
        id: exec
        engine: "executable"
        connectedSources: []
        onNewData: (source, data) => {
            disconnectSource(source) // so the next refresh runs the command again
            try {
                root.items = JSON.parse(data["stdout"])
                root.error = ""
            } catch (e) {
                root.error = "burnrate failed: " + (data["stderr"] || data["stdout"] || e)
            }
        }
    }

    Timer {
        interval: 15000
        running: true
        repeat: true
        triggeredOnStart: true
        onTriggered: root.refresh()
    }

    compactRepresentation: MouseArea {
        Layout.minimumWidth: row.implicitWidth
        Layout.preferredWidth: row.implicitWidth
        onClicked: root.refresh()

        RowLayout {
            id: row
            anchors.fill: parent
            spacing: Kirigami.Units.largeSpacing

            PlasmaComponents.Label {
                visible: root.items.length === 0
                text: root.error !== "" ? "burnrate ?" : "burnrate"
                color: Kirigami.Theme.disabledTextColor
            }

            Repeater {
                model: root.items
                delegate: RowLayout {
                    required property var modelData
                    spacing: Kirigami.Units.smallSpacing

                    PlasmaComponents.Label {
                        text: modelData.glyph || modelData.name
                        font.family: modelData.glyph ? "Symbols Nerd Font Mono" : Kirigami.Theme.defaultFont.family
                        color: modelData.tint || Kirigami.Theme.textColor
                    }
                    PlasmaComponents.Label {
                        visible: !!modelData.cost
                        text: modelData.cost || ""
                    }
                    PlasmaComponents.Label {
                        visible: !!modelData.quota
                        text: modelData.quota || ""
                        color: root.levelColor(modelData.level)
                    }
                }
            }
        }
    }

    fullRepresentation: PlasmaComponents.Label {
        text: root.error !== "" ? root.error : root.tooltipText()
        textFormat: Text.RichText
        padding: Kirigami.Units.largeSpacing
    }
}
