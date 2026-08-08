## goal

to build a MacOS FileProvider app that uses a kopia repository as its backend.

begin by writing a detailed proposal. use bullet points. I will iterate with you on the design doc
so point out all important questions at this juncture and we will resolve iteratively.
write the proposal to design.md

final deliverable for this stage is a detailed design doc containing a series of well
structured prompts that can be inovked efficiently by sub-agents.

## tools

- use `ugrep` (in path) for code searches
- stipulate GOMODCACHE=/Users/rjkroege/.go-mod

## approach

- construct a Swift app / extension based on [Synchronizing files using file provider extensions | Apple Developer Documentation](https://developer.apple.com/documentation/fileprovider/synchronizing-files-using-file-provider-extensions?language=objc)
- this code is in fruitbasket-example directory. do not modify. instead create new (minimal code)
- the implementation of the file actions should be w.r.t. kopia
- add kopia as a git subtree here. take kopia from ../_builds/kopia. use the better-storj branch because i want my built artifact to support storj

- use Kopia "sparse restore" to create a "backing tree" for the FileProvider
- reify files from the "sparse restore"
- determine if FileProvider in-filesystem placeholders can hold the Kopia `.kopia-entry` metadata.

### idea for operation
If FileProvider placeholders can hold the Kopia .kopia-entry metadata:

- build an in-memory Go filesystem for deltas and hand this filesystem to the Kopia to create
snapshots. 
- Observe that the in-memory Go filesystem can use kopia .kopia-entry for all unchanged
files to reduce kopia snapshot taking time.
- reify files from kopia repo into real filesystem following "sparse restore" code paths
- place .kopia-entry data in filesystem placeholders

### code structuring

- build Go library containing kopia code and the implementation
- link this code into the Swift application
- Swift calls into Go library to implement the FileProvider contract.

### additional observations

- try to use kopia API surface used by the implementation of the command line tools
- but modifications may be necessary.
- keep these modifications in the subtree
- always commit changes to the subtree separately from the maintree
- must setup a test repo and use that for debugging. note need for this.
