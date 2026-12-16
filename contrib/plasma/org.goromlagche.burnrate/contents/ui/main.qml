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
    property int hoveredIndex: 0

    preferredRepresentation: compactRepresentation
    toolTipItem: tipLoader
    onExpandedChanged: if (expanded) refresh()

    function refresh() {
        exec.connectSource(command)
    }

    // "Weekly: 89% used, resets Sun 20 Dec 16:30, ▲ 2.1× pace"
    function limitParts(note) {
        const m = note.match(/^(.*?): (\d+(?:\.\d+)?)% used(?:, (.*))?$/)
        if (!m) {
            return null
        }
        let tail = m[3] || "", pace = "", paceCrit = false
        const i = tail.indexOf("▲")
        if (i >= 0) {
            pace = tail.slice(i)
            tail = tail.slice(0, i).replace(/,\s*$/, "")
            const pm = pace.match(/(\d+(?:\.\d+)?)×/)
            paceCrit = !!(pm && parseFloat(pm[1]) >= 2.0)
        }
        return { label: m[1], pct: parseFloat(m[2]), tail: tail, pace: pace, paceCrit: paceCrit }
    }

    function escapeHtml(s) {
        return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
    }

    function quotaRichText(quota, pace) {
        const esc = escapeHtml(quota || "")
        if (!pace || esc.indexOf("▲") < 0) return esc
        const c = pace === "crit" ? Kirigami.Theme.negativeTextColor : Kirigami.Theme.neutralTextColor
        return esc.replace(/▲/g, "<font color=\"" + c + "\">▲</font>")
    }

    function pctColor(p) {
        if (p >= 85) return Kirigami.Theme.negativeTextColor
        if (p >= 60) return Kirigami.Theme.neutralTextColor
        return Kirigami.Theme.positiveTextColor
    }

    function levelColor(level) {
        switch (level) {
        case "warn": return Kirigami.Theme.neutralTextColor
        case "crit": return Kirigami.Theme.negativeTextColor
        case "stale": return Kirigami.Theme.disabledTextColor
        default: return Kirigami.Theme.positiveTextColor
        }
    }

    function rowCost(row) {
        for (let j = row.length - 1; j >= 1; j--) {
            if (row[j].startsWith("$")) {
                const v = parseFloat(row[j].slice(1))
                if (!isNaN(v)) return v
            }
        }
        return 0
    }

    // The table as grid cells: header, days with a spend bar, a rule, the month.
    function cells(rows) {
        if (!rows || rows.length === 0) return []
        // Nothing spent this month: skip the table, it would only say $0.00.
        const month = rows.find(r => r[0] === "month")
        if (month && rowCost(month) === 0) return []
        const today = Qt.formatDate(new Date(), "MM-dd")
        const cols = rows[0].length
        let maxDay = 0
        rows.forEach(r => { if (r[0] !== "" && r[0] !== "month") maxDay = Math.max(maxDay, rowCost(r)) })
        const out = []
        rows.forEach((r, i) => {
            const header = i === 0 && r[0] === ""
            const month = r[0] === "month"
            if (month && i > 0) out.push({ kind: "rule", span: cols + 1 })
            r.forEach((c, j) => out.push({
                kind: "text", text: c, right: j > 0, dim: header || (j === 0 && !month && r[0] !== today),
                bold: month || r[0] === today, small: header
            }))
            for (let j = r.length; j < cols; j++) {
                out.push({ kind: "text", text: "", right: true, dim: false, bold: false, small: false })
            }
            out.push({ kind: "spark", frac: header || month || maxDay === 0 ? 0 : rowCost(r) / maxDay })
        })
        return out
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

    // One tool: header, the last days, then limits and accounts.
    component ToolCard: ColumnLayout {
        id: card
        required property var tool
        readonly property color accent: tool.tint || Kirigami.Theme.highlightColor
        readonly property real labelWidth: {
            let n = 7
            for (const s of (tool.notes || [])) {
                const l = root.limitParts(s)
                if (l) n = Math.max(n, l.label.length)
            }
            return Kirigami.Units.gridUnit * Math.min(9.5, Math.max(5, n * 0.58))
        }
        spacing: Kirigami.Units.smallSpacing
        Layout.maximumWidth: Kirigami.Units.gridUnit * 28

        RowLayout {
            spacing: Kirigami.Units.smallSpacing
            PlasmaComponents.Label {
                visible: !!card.tool.glyph
                text: card.tool.glyph || ""
                font.family: "Symbols Nerd Font Mono"
                font.pointSize: Kirigami.Theme.defaultFont.pointSize * 1.3
                color: card.accent
            }
            PlasmaComponents.Label {
                text: card.tool.name
                font.weight: Font.Bold
                font.pointSize: Kirigami.Theme.defaultFont.pointSize * 1.15
            }
            PlasmaComponents.Label {
                text: card.tool.basis || ""
                font: Kirigami.Theme.smallFont
                color: Kirigami.Theme.disabledTextColor
                Layout.alignment: Qt.AlignBaseline
            }
        }

        GridLayout {
            visible: root.cells(card.tool.rows).length > 0
            Layout.topMargin: Kirigami.Units.smallSpacing
            columns: card.tool.rows && card.tool.rows.length ? card.tool.rows[0].length + 1 : 1
            columnSpacing: Kirigami.Units.largeSpacing
            rowSpacing: 1

            Repeater {
                model: root.cells(card.tool.rows)
                delegate: Item {
                    required property var modelData
                    Layout.columnSpan: modelData.span || 1
                    Layout.fillWidth: modelData.kind === "rule"
                    Layout.alignment: modelData.right ? Qt.AlignRight : Qt.AlignLeft
                    implicitWidth: modelData.kind === "text" ? label.implicitWidth : modelData.kind === "spark" ? Kirigami.Units.gridUnit * 3 : 1
                    implicitHeight: modelData.kind === "rule" ? Kirigami.Units.smallSpacing * 2 : label.implicitHeight

                    PlasmaComponents.Label {
                        id: label
                        visible: modelData.kind === "text"
                        anchors.right: modelData.right ? parent.right : undefined
                        text: modelData.text || ""
                        font.weight: modelData.bold ? Font.Bold : Font.Normal
                        font.pointSize: Kirigami.Theme.defaultFont.pointSize * (modelData.small ? 0.85 : 1)
                        font.features: { "tnum": 1 }
                        color: modelData.dim ? Kirigami.Theme.disabledTextColor : Kirigami.Theme.textColor
                    }
                    Rectangle { // spend bar
                        visible: modelData.kind === "spark" && modelData.frac > 0
                        anchors.verticalCenter: parent.verticalCenter
                        width: Math.max(2, parent.implicitWidth * (modelData.frac || 0))
                        height: Kirigami.Units.smallSpacing * 1.5
                        radius: height / 2
                        color: card.accent
                        opacity: 0.85
                    }
                    Rectangle { // rule above the month
                        visible: modelData.kind === "rule"
                        anchors.verticalCenter: parent.verticalCenter
                        width: parent.width
                        height: 1
                        color: Kirigami.Theme.disabledTextColor
                        opacity: 0.4
                    }
                }
            }
        }

        Repeater {
            model: card.tool.notes || []
            delegate: Loader {
                id: note
                required property string modelData
                readonly property var limit: root.limitParts(modelData)
                Layout.fillWidth: true
                Layout.topMargin: modelData === "" ? Kirigami.Units.smallSpacing : 0
                sourceComponent: modelData === "" ? gap
                    : limit ? limitRow
                    : /^[●○] /.test(modelData) ? accountRow
                    : plainRow

                Component {
                    id: gap
                    Item { implicitHeight: 1 }
                }
                Component {
                    id: limitRow
                    RowLayout {
                        spacing: Kirigami.Units.smallSpacing
                        PlasmaComponents.Label {
                            text: note.limit.label
                            elide: Text.ElideRight
                            Layout.preferredWidth: card.labelWidth
                            Layout.minimumWidth: card.labelWidth
                            Layout.maximumWidth: card.labelWidth
                        }
                        Rectangle { // quota track and fill
                            Layout.preferredWidth: Kirigami.Units.gridUnit * 5
                            Layout.minimumWidth: Kirigami.Units.gridUnit * 5
                            Layout.maximumWidth: Kirigami.Units.gridUnit * 5
                            Layout.alignment: Qt.AlignVCenter
                            implicitHeight: Kirigami.Units.smallSpacing * 1.5
                            radius: height / 2
                            color: Qt.alpha(Kirigami.Theme.textColor, 0.15)
                            Rectangle {
                                width: parent.width * Math.max(0, Math.min(1, note.limit.pct / 100))
                                height: parent.height
                                radius: parent.radius
                                color: root.pctColor(note.limit.pct)
                            }
                        }
                        PlasmaComponents.Label {
                            text: Math.round(note.limit.pct) + "%"
                            color: root.pctColor(note.limit.pct)
                            font.features: { "tnum": 1 }
                            horizontalAlignment: Text.AlignRight
                            Layout.preferredWidth: Kirigami.Units.gridUnit * 2.2
                            Layout.minimumWidth: Kirigami.Units.gridUnit * 2.2
                            Layout.maximumWidth: Kirigami.Units.gridUnit * 2.2
                            Layout.rightMargin: Kirigami.Units.smallSpacing
                        }
                        PlasmaComponents.Label {
                            text: note.limit.tail
                            font: Kirigami.Theme.smallFont
                            color: Kirigami.Theme.disabledTextColor
                            elide: Text.ElideRight
                            Layout.maximumWidth: Kirigami.Units.gridUnit * 10
                        }
                        PlasmaComponents.Label {
                            visible: note.limit.pace !== ""
                            text: note.limit.pace
                            font: Kirigami.Theme.smallFont
                            color: note.limit.paceCrit ? Kirigami.Theme.negativeTextColor : Kirigami.Theme.neutralTextColor
                        }
                        Item { Layout.fillWidth: true }
                    }
                }
                Component {
                    id: accountRow
                    RowLayout {
                        readonly property bool active: note.modelData.startsWith("●")
                        readonly property string rest: note.modelData.slice(2)
                        readonly property var m: rest.match(/^(.*) \(([^)]*)\)$/)
                        spacing: Kirigami.Units.smallSpacing
                        PlasmaComponents.Label {
                            text: parent.active ? "●" : "○"
                            color: parent.active ? card.accent : Kirigami.Theme.disabledTextColor
                        }
                        PlasmaComponents.Label {
                            text: parent.m ? parent.m[1] : parent.rest
                            font.weight: parent.active ? Font.Bold : Font.Normal
                            color: parent.active ? Kirigami.Theme.textColor : Kirigami.Theme.disabledTextColor
                        }
                        PlasmaComponents.Label {
                            visible: !!(parent.m && parent.m[2])
                            text: parent.m && parent.m[2] ? parent.m[2] : ""
                            font: Kirigami.Theme.smallFont
                            color: Kirigami.Theme.disabledTextColor
                        }
                        Item { Layout.fillWidth: true }
                    }
                }
                Component {
                    id: plainRow
                    PlasmaComponents.Label {
                        text: note.modelData
                        font: note.modelData.startsWith("Updated") || note.modelData.endsWith(":") ? Kirigami.Theme.smallFont : Kirigami.Theme.defaultFont
                        color: note.modelData.startsWith("Updated") ? Kirigami.Theme.disabledTextColor : Kirigami.Theme.textColor
                        elide: Text.ElideRight
                        Layout.maximumWidth: Kirigami.Units.gridUnit * 28
                    }
                }
            }
        }
    }

    // Hover: the card of the tool under the pointer.
    Item {
        id: tipLoader
        implicitWidth: tipCard.implicitWidth + Kirigami.Units.largeSpacing * 2
        implicitHeight: tipCard.implicitHeight + Kirigami.Units.largeSpacing * 2
        Loader {
            id: tipCard
            x: Kirigami.Units.largeSpacing
            y: Kirigami.Units.largeSpacing
            active: root.items.length > 0 || root.error !== ""
            sourceComponent: root.items.length > 0 ? oneCard : errorLabel
            Component {
                id: oneCard
                ToolCard { tool: root.items[Math.min(root.hoveredIndex, root.items.length - 1)] }
            }
            Component {
                id: errorLabel
                PlasmaComponents.Label { text: root.error }
            }
        }
    }

    compactRepresentation: MouseArea {
        Layout.minimumWidth: row.implicitWidth
        Layout.preferredWidth: row.implicitWidth
        hoverEnabled: true
        onClicked: root.expanded = !root.expanded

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
                    required property int index
                    spacing: Kirigami.Units.smallSpacing
                    HoverHandler {
                        onHoveredChanged: if (hovered) root.hoveredIndex = index
                    }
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
                        visible: !modelData.quota && !!modelData.tag
                        text: modelData.tag || ""
                        color: Kirigami.Theme.disabledTextColor
                    }
                    PlasmaComponents.Label {
                        visible: !!modelData.quota
                        textFormat: Text.StyledText
                        text: root.quotaRichText(modelData.quota, modelData.pace)
                        color: root.levelColor(modelData.level)
                    }
                }
            }
        }
    }

    // Click: every tool's card.
    fullRepresentation: ColumnLayout {
        Layout.minimumWidth: Kirigami.Units.gridUnit * 18
        Layout.preferredWidth: implicitWidth
        Layout.preferredHeight: implicitHeight
        spacing: Kirigami.Units.largeSpacing * 2

        PlasmaComponents.Label {
            visible: root.error !== "" || root.items.length === 0
            text: root.error !== "" ? root.error : "No tools used yet."
            Layout.margins: Kirigami.Units.largeSpacing
        }
        Repeater {
            model: root.items
            delegate: ToolCard {
                required property var modelData
                tool: modelData
                Layout.margins: Kirigami.Units.largeSpacing
            }
        }
    }
}
