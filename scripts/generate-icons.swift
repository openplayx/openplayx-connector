// Run from the Connector repository: swift scripts/generate-icons.swift
// Geometry comes from deploy/desktop/connector-logo.svg (the selected Bridge).
import AppKit

let root = URL(fileURLWithPath: FileManager.default.currentDirectoryPath)
let fm = FileManager.default
let svg = try String(contentsOf: root.appendingPathComponent("deploy/desktop/connector-logo.svg"), encoding: .utf8)
let pathPattern = try NSRegularExpression(pattern: #"id="bridge" d="([^"]+)""#)
guard let match = pathPattern.firstMatch(in: svg, range: NSRange(svg.startIndex..., in: svg)),
      let range = Range(match.range(at: 1), in: svg) else { fatalError("Missing Bridge path") }
let pathText = String(svg[range])
let tokenPattern = try NSRegularExpression(pattern: #"[MLHQZ]|-?\d+(?:\.\d+)?"#)
let tokens = tokenPattern.matches(in: pathText, range: NSRange(pathText.startIndex..., in: pathText)).map {
    String(pathText[Range($0.range, in: pathText)!])
}
let path = CGMutablePath()
var index = 0
var point = CGPoint.zero
func number() -> CGFloat {
    defer { index += 1 }
    guard index < tokens.count, let value = Double(tokens[index]) else { fatalError("Invalid path coordinate") }
    return CGFloat(value)
}
while index < tokens.count {
    let command = tokens[index]; index += 1
    switch command {
    case "M": point = CGPoint(x: number(), y: number()); path.move(to: point)
    case "L": point = CGPoint(x: number(), y: number()); path.addLine(to: point)
    case "H": point.x = number(); path.addLine(to: point)
    case "Q":
        let control = CGPoint(x: number(), y: number())
        point = CGPoint(x: number(), y: number()); path.addQuadCurve(to: point, control: control)
    case "Z": path.closeSubpath()
    default: fatalError("Unsupported path command: \(command)")
    }
}
let cs = CGColorSpace(name: CGColorSpace.sRGB)!
let teal = CGColor(colorSpace: cs, components: [36/255.0, 201/255.0, 174/255.0, 1])!
let charcoal = CGColor(colorSpace: cs, components: [16/255.0, 17/255.0, 21/255.0, 1])!
func png(_ size: Int, desktop: Bool, foreground: Bool = false) -> Data {
    let context = CGContext(data: nil, width: size, height: size, bitsPerComponent: 8,
        bytesPerRow: size * 4, space: cs, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    let edge = CGFloat(size)
    if desktop {
        // Match the existing OpenPlayX macOS safe margin and rounded silhouette.
        let rect = CGRect(x: edge * 0.06, y: edge * 0.06, width: edge * 0.88, height: edge * 0.88)
        context.addPath(CGPath(roundedRect: rect, cornerWidth: edge * 0.19, cornerHeight: edge * 0.19, transform: nil))
        context.clip()
        context.translateBy(x: rect.minX, y: rect.minY)
        context.scaleBy(x: rect.width / 1024, y: rect.height / 1024)
    } else {
        context.scaleBy(x: edge / 1024, y: edge / 1024)
    }
    if !foreground { context.setFillColor(charcoal); context.fill(CGRect(x: 0, y: 0, width: 1024, height: 1024)) }
    context.setFillColor(teal); context.addPath(path); context.fillPath()
    context.translateBy(x: 0, y: 1024); context.scaleBy(x: 1, y: -1)
    context.addPath(path); context.fillPath()
    return NSBitmapImageRep(cgImage: context.makeImage()!).representation(using: .png, properties: [:])!
}
let desktop = root.appendingPathComponent("deploy/desktop")
try png(1024, desktop: false).write(to: desktop.appendingPathComponent("app_icon.png"))
try png(256, desktop: false).write(to: desktop.appendingPathComponent("linux-icon.png"))
try png(64, desktop: false, foreground: true).write(to: desktop.appendingPathComponent("status-icon.png"))
let native = root.appendingPathComponent("src/desktop-assets")
try fm.createDirectory(at: native, withIntermediateDirectories: true)
try png(64, desktop: false, foreground: true).write(to: native.appendingPathComponent("icon.png"))
let web = root.appendingPathComponent("src/web")
try svg.write(to: web.appendingPathComponent("connector-logo.svg"), atomically: true, encoding: .utf8)
let icon = svg.replacingOccurrences(of: "<defs>", with: "<rect width=\"1024\" height=\"1024\" rx=\"180\" fill=\"#101115\"/><defs>")
try icon.write(to: web.appendingPathComponent("connector-icon.svg"), atomically: true, encoding: .utf8)
func be32(_ value: Int) -> Data {
    Data((0..<4).reversed().map { UInt8((value >> ($0 * 8)) & 255) })
}
// ICNS permits PNG payloads for standard and Retina image element types.
var elements = Data()
for (type, size) in [("icp4",16),("icp5",32),("icp6",64),("ic07",128),("ic08",256),
                     ("ic09",512),("ic10",1024),("ic11",32),("ic12",64),("ic13",256),("ic14",512)] {
    let data = png(size, desktop: true)
    elements.append(Data(type.utf8)); elements.append(be32(data.count + 8)); elements.append(data)
}
var icns = Data("icns".utf8); icns.append(be32(elements.count + 8)); icns.append(elements)
try icns.write(to: desktop.appendingPathComponent("AppIcon.icns"))
func le(_ value: Int, _ count: Int) -> [UInt8] { (0..<count).map { UInt8((value >> ($0 * 8)) & 255) } }
let sizes = [16, 24, 32, 48, 64, 128, 256]
let frames = sizes.map { png($0, desktop: true) }
var ico = Data(le(0, 2) + le(1, 2) + le(sizes.count, 2))
var offset = 6 + 16 * sizes.count
for (size, frame) in zip(sizes, frames) {
    ico.append(contentsOf: [UInt8(size == 256 ? 0 : size), UInt8(size == 256 ? 0 : size), 0, 0])
    ico.append(contentsOf: le(1, 2) + le(32, 2) + le(frame.count, 4) + le(offset, 4))
    offset += frame.count
}
for frame in frames { ico.append(frame) }
try ico.write(to: desktop.appendingPathComponent("app_icon.ico"))
try ico.write(to: native.appendingPathComponent("icon.ico"))
print("Generated Bridge PNG, macOS ICNS, Windows ICO and web SVG assets.")
