import AppKit

/// The menu bar icon: an eye that shows the state, then the d of Orbitron Bold. It is drawn, not a
/// template image, so the pupil keeps its green while the rest follows a light or a dark menu bar.
enum StatusIcon {
    static func image(_ state: RecordingState) -> NSImage {
        let image = NSImage(size: NSSize(width: 34, height: 16), flipped: true) { _ in
            draw(state)
            return true
        }
        // The menu bar changes between light and dark under the icon, so no drawing is kept.
        image.cacheMode = .never
        image.accessibilityDescription = "Dashcam: \(state.title)"
        return image
    }

    private static func draw(_ state: RecordingState) {
        NSColor.labelColor.set()
        eyelids.fill()
        letter.fill()
        cut { circle(12, 8, 4.5).fill() }
        if state == .paused {
            stroke((10.7, 6.2), (10.7, 9.8), width: 1.5)
            stroke((13.3, 6.2), (13.3, 9.8), width: 1.5)
            return
        }
        (state == .recording ? NSColor.systemGreen : .labelColor).setFill()
        circle(12, 8, 3.1).fill()
        cut { circle(13.2, 6.8, 0.85).fill() }
        if state == .degraded { drawWarning() }
        if state == .stopped {
            cut { stroke((4, 15), (20, 1), width: 3.4) }
            stroke((4, 15), (20, 1), width: 1.5)
        }
    }

    private static func drawWarning() {
        cut { circle(20.6, 3.4, 3.6).fill() }
        NSColor.systemOrange.setFill()
        circle(20.6, 3.4, 2.9).fill()
        NSColor.black.set()
        stroke((20.6, 1.9), (20.6, 3.8), width: 1.1)
        circle(20.6, 5.3, 0.6).fill()
    }

    /// Erases what draw covers, so the menu bar shows through.
    private static func cut(_ draw: () -> Void) {
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current?.compositingOperation = .clear
        draw()
        NSGraphicsContext.restoreGraphicsState()
    }

    private static func circle(_ x: Double, _ y: Double, _ radius: Double) -> NSBezierPath {
        NSBezierPath(ovalIn: NSRect(x: x - radius, y: y - radius, width: 2 * radius, height: 2 * radius))
    }

    private static func stroke(_ from: (Double, Double), _ to: (Double, Double), width: Double) {
        let path = NSBezierPath()
        path.lineWidth = width
        path.lineCapStyle = .round
        path.move(to: NSPoint(x: from.0, y: from.1))
        path.line(to: NSPoint(x: to.0, y: to.1))
        path.stroke()
    }

    private static var eyelids: NSBezierPath {
        let path = NSBezierPath()
        path.move(to: NSPoint(x: 1.5, y: 8))
        path.curve(to: NSPoint(x: 22.5, y: 8), controlPoint1: NSPoint(x: 6, y: 1.4), controlPoint2: NSPoint(x: 18, y: 1.4))
        path.curve(to: NSPoint(x: 1.5, y: 8), controlPoint1: NSPoint(x: 18, y: 14.6), controlPoint2: NSPoint(x: 6, y: 14.6))
        path.close()
        return path
    }

    /// The outline of Orbitron's d at weight 700, 1000 units to the em and y up, at 13 pt.
    private static var letter: NSBezierPath {
        let path = NSBezierPath()
        path.windingRule = .evenOdd
        path.move(to: NSPoint(x: 161, y: 0))
        path.spline([(122, 0), (60, 38), (23, 100), (23, 138)])
        path.line(to: NSPoint(x: 23, y: 442))
        path.spline([(23, 480), (60, 542), (122, 580), (161, 580)])
        for (x, y) in [(482, 580), (482, 770), (613, 770), (613, 0)] { path.line(to: NSPoint(x: x, y: y)) }
        path.close()
        path.move(to: NSPoint(x: 167, y: 131))
        path.line(to: NSPoint(x: 470, y: 131))
        path.spline([(475, 131), (482, 138), (482, 143)])
        path.line(to: NSPoint(x: 482, y: 437))
        path.spline([(482, 442), (475, 449), (470, 449)])
        path.line(to: NSPoint(x: 167, y: 449))
        path.spline([(162, 449), (155, 442), (155, 437)])
        path.line(to: NSPoint(x: 155, y: 143))
        path.spline([(155, 138), (162, 131), (167, 131)])
        path.close()
        path.transform(using: AffineTransform(m11: 0.013, m12: 0, m21: 0, m22: -0.013, tX: 25.06, tY: 12.6))
        return path
    }
}

extension NSBezierPath {
    /// Adds a TrueType curve: every point but the last is a control point, and the curve passes
    /// halfway between each two of them.
    fileprivate func spline(_ points: [(Double, Double)]) {
        for i in 0..<(points.count - 1) {
            let control = points[i], next = points[i + 1]
            let end = i == points.count - 2 ? next : ((control.0 + next.0) / 2, (control.1 + next.1) / 2)
            curve(to: NSPoint(x: end.0, y: end.1), controlPoint: NSPoint(x: control.0, y: control.1))
        }
    }
}
