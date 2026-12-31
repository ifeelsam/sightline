import AVKit
import SwiftUI

/// Recordings and photos on the hub.
struct FilesView: View {
    @EnvironmentObject private var hub: HubModel
    @State private var shown = true
    @State private var open: MediaFile?
    @State private var deleting: MediaFile?
    @State private var player = AVPlayer()

    var body: some View {
        VSplitView {
            if let f = open, let u = hub.url(f) {
                Group {
                    if f.isPhoto {
                        AsyncImage(url: u) { $0.resizable().scaledToFit() } placeholder: { ProgressView() }
                    } else { VideoPlayer(player: player) }
                }
                .frame(maxWidth: .infinity, minHeight: 240, idealHeight: 420, maxHeight: .infinity).background(.black)
            }
            if hub.files.isEmpty { Text("No recordings yet").foregroundStyle(.secondary).frame(maxWidth: .infinity, maxHeight: .infinity) } else { table }
        }
        .navigationTitle("Recordings")
        .navigationSubtitle("\(hub.files.count) file\(hub.files.count == 1 ? "" : "s") on \(hub.hubName)")
        .toolbar {
            ToolbarItemGroup {
                Button { if let f = open { Task { await hub.save(f) } } } label: { Label("Save", systemImage: "arrow.down.circle") }.help("Save a copy in Downloads").disabled(open == nil)
                Button { deleting = open } label: { Label("Delete", systemImage: "trash") }.help("Delete from the hub").disabled(open == nil)
            }
        }
        .onWindowShown { shown = $0; if !$0 { player.pause() } }
        .task { while !Task.isCancelled { if shown { await hub.loadFiles() }; try? await Task.sleep(nanoseconds: 5_000_000_000) } }
        .onChange(of: open) { f in
            player.replaceCurrentItem(with: f.flatMap { $0.isPhoto ? nil : hub.url($0) }.map(AVPlayerItem.init(url:)))
            if f?.isPhoto == false { player.play() }
        }
        .onChange(of: hub.files) { all in if let f = open, !all.contains(f) { open = nil } }
        .onDisappear { player.replaceCurrentItem(with: nil) }
        .confirmationDialog("Delete \(deleting?.name ?? "")?", isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }), presenting: deleting) { f in
            Button("Delete", role: .destructive) { Task { await hub.delete(f) } }
        } message: { _ in Text("It is deleted from the hub. This cannot be undone.") }
    }

    private var table: some View {
        Table(hub.files, selection: Binding(get: { open?.id }, set: { id in open = hub.files.first { $0.id == id } })) {
            TableColumn("Name") { f in Label(f.name, systemImage: f.isPhoto ? "photo" : "film") }.width(min: 200)
            TableColumn("Camera") { f in Text(hub.cameras.first { $0.id == f.camera }?.title ?? f.camera) }
            TableColumn("Recorded") { f in Text(hubDate(f.time)?.formatted(date: .abbreviated, time: .shortened) ?? "") }
            TableColumn("Size") { f in Text(Int64(f.size).formatted(.byteCount(style: .file))).monospacedDigit() }.width(80)
        }
        .contextMenu(forSelectionType: MediaFile.ID.self) { ids in
            if let f = hub.files.first(where: { ids.contains($0.id) }) {
                Button("Save in Downloads") { Task { await hub.save(f) } }
                Button("Delete…", role: .destructive) { deleting = f }
            }
        }
        .frame(minHeight: 140)
    }
}
