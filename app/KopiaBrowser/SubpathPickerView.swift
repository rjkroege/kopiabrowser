// Directory picker for prompts/091: mounts a *subpath* of a connected
// source as its own domain, instead of always mounting the entire source —
// so fileproviderd only tracks the subtree actually in use. Browses lazily,
// one directory level at a time (DomainModel.listSubpathChildren), never an
// upfront full-tree walk. Presented as a sheet from SnapshotPickerView's
// "Mount subpath…" button next to the existing "Mount read-write" toggle.
//
// The mounted domain's `source` stays the unchanged, full base source —
// only `subpath` differs — so every subpath domain of one source commits
// into that source's single shared snapshot lineage (prompts/091's
// resolved design question), never an independent one.

import KopiaExtension
import SwiftUI

struct SubpathPickerView: View {
    @ObservedObject var model: DomainModel
    let source: String
    let sourceDisplayName: String

    @Environment(\.dismiss) private var dismiss

    /// Lazily fetched children per path (relative to source's root; "" is
    /// the top level), cached so re-expanding doesn't re-fetch — the same
    /// shape as SnapshotPickerView's snapshotsBySource, one level deeper.
    @State private var childrenByPath: [String: [SourceDirEntryOut]] = [:]
    @State private var loadingPaths: Set<String> = []
    @State private var loadErrorByPath: [String: String] = [:]
    @State private var expandedPaths: Set<String> = []

    @State private var selectedPath: String?
    @State private var mountName = ""
    /// prompts/125: a r/o subdomain never commits, so it may overlap any
    /// other subdomain of the kTLD, including a r/w one of the same path.
    @State private var readOnly = false
    @State private var errorMessage: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Text("Mount a Subpath of \(sourceDisplayName)").font(.headline)
                Spacer()
                Button("Cancel") { dismiss() }
                    .keyboardShortcut(.cancelAction)
            }
            .padding()

            Divider()

            List {
                rows(prefix: "", depth: 0)
            }
            .listStyle(.plain)
            .scrollContentBackground(.hidden)
            .background(Color(nsColor: .controlBackgroundColor))

            Divider()

            footer
        }
        .frame(width: 480, height: 420)
        .task { loadChildren(path: "") }
    }

    @ViewBuilder
    private var footer: some View {
        VStack(alignment: .leading, spacing: 8) {
            if let selectedPath {
                HStack {
                    Text("Selected:").foregroundStyle(.secondary)
                    Text(selectedPath).bold()
                }
                TextField("Mount name", text: $mountName)
                    .textFieldStyle(.roundedBorder)
                Toggle("Read-only", isOn: $readOnly)
                    .help("A read-only mount can sit beside a read/write mount of the same path")
            } else {
                Text("Choose a directory to mount as its own domain.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }

            if let reason = overlapReason {
                Label(reason, systemImage: "exclamationmark.triangle.fill")
                    .font(.caption)
                    .foregroundStyle(.orange)
            }

            if let errorMessage {
                Text(errorMessage).font(.caption).foregroundStyle(.red)
            }

            HStack {
                Spacer()
                Button("Mount") { mount() }
                    .keyboardShortcut(.defaultAction)
                    .disabled(selectedPath == nil || overlapReason != nil)
            }
        }
        .padding()
    }

    /// Live validation feedback (prompts/091 Task 3/5), re-checked on every
    /// selection change — surfaced inline here rather than only as a
    /// post-hoc error from addDomain.
    private var overlapReason: String? {
        guard let selectedPath else { return nil }
        return model.canMountSubpath(source: source, subpath: selectedPath, readOnly: readOnly).reason
    }

    // Explicit AnyView, not `some View`: this function calls itself to
    // render nested directory levels, and an opaque return type can't be
    // inferred in terms of itself for a genuinely recursive view.
    private func rows(prefix: String, depth: Int) -> AnyView {
        if loadingPaths.contains(prefix) {
            return AnyView(
                HStack {
                    ProgressView().controlSize(.small)
                    Text("Loading…").font(.caption).foregroundStyle(.secondary)
                }
                .padding(.leading, indent(depth) + 12)
            )
        } else if let error = loadErrorByPath[prefix] {
            return AnyView(
                Text("Couldn't load: \(error)")
                    .font(.caption).foregroundStyle(.secondary)
                    .padding(.leading, indent(depth) + 12)
            )
        }

        let children = childrenByPath[prefix] ?? []
        if children.isEmpty {
            return AnyView(
                Text("No subdirectories")
                    .font(.caption).foregroundStyle(.secondary)
                    .padding(.leading, indent(depth) + 12)
            )
        }

        return AnyView(
            ForEach(children) { child in
                let childPath = prefix.isEmpty ? child.name : "\(prefix)/\(child.name)"
                VStack(alignment: .leading, spacing: 0) {
                    directoryRow(name: child.name, path: childPath, depth: depth)
                    if expandedPaths.contains(childPath) {
                        rows(prefix: childPath, depth: depth + 1)
                    }
                }
            }
        )
    }

    private func indent(_ depth: Int) -> CGFloat { CGFloat(depth) * 16 }

    private func directoryRow(name: String, path: String, depth: Int) -> some View {
        HStack {
            Button {
                toggleExpanded(path)
            } label: {
                Image(systemName: "chevron.right")
                    .rotationEffect(.degrees(expandedPaths.contains(path) ? 90 : 0))
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .frame(width: 12)
            }
            .buttonStyle(.plain)

            Image(systemName: "folder")
            Text(name)
            Spacer()
            Button(selectedPath == path ? "Selected" : "Choose") {
                selectedPath = path
                mountName = name
                errorMessage = nil
            }
            .buttonStyle(.bordered)
            .disabled(selectedPath == path)
        }
        .padding(.leading, indent(depth))
        .padding(.vertical, 2)
    }

    private func toggleExpanded(_ path: String) {
        if expandedPaths.contains(path) {
            expandedPaths.remove(path)
        } else {
            expandedPaths.insert(path)
            loadChildren(path: path)
        }
    }

    private func loadChildren(path: String) {
        guard childrenByPath[path] == nil, !loadingPaths.contains(path) else { return }

        loadingPaths.insert(path)
        loadErrorByPath[path] = nil

        Task { @MainActor in
            defer { loadingPaths.remove(path) }
            do {
                let entries = try await model.listSubpathChildren(source: source, path: path)
                childrenByPath[path] = entries.sorted {
                    $0.name.localizedStandardCompare($1.name) == .orderedAscending
                }
            } catch {
                loadErrorByPath[path] = error.localizedDescription
            }
        }
    }

    private func mount() {
        guard let selectedPath else { return }

        let check = model.canMountSubpath(source: source, subpath: selectedPath, readOnly: readOnly)
        guard check.ok else {
            errorMessage = check.reason
            return
        }

        let name = mountName.trimmingCharacters(in: .whitespaces)
        model.addDomain(displayName: name.isEmpty ? selectedPath : name,
                        source: source, readOnly: readOnly, subpath: selectedPath)
        dismiss()
    }
}

#Preview {
    SubpathPickerView(model: DomainModel(), source: "user@host:/path", sourceDisplayName: "path")
}
