//go:build !windows
// +build !windows

package sync

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/loft-sh/devspace/pkg/util/log"

	"github.com/loft-sh/devspace/helper/server"
	"github.com/loft-sh/devspace/pkg/devspace/config/versions/latest"
	"github.com/pkg/errors"
)

func initTestDirs(t *testing.T) (string, string, string) {
	testRemotePath, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	testLocalPath, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return testRemotePath, testLocalPath, outside
}

func createTestSyncClient(testLocalPath string, testCases testCaseList) (*Sync, error) {
	sync, err := NewSync(context.Background(), testLocalPath, getSyncOptions(testCases))
	if err != nil {
		return nil, err
	}

	sync.onError = make(chan error)
	return sync, nil
}

// startTestSync starts downstream and upstream servers around the given sync client
func startTestSync(t *testing.T, syncClient *Sync, remote string) {
	// Start the downstream server
	downClientReader, downClientWriter, _ := os.Pipe()
	downServerReader, downServerWriter, _ := os.Pipe()
	t.Cleanup(func() {
		downClientReader.Close()
		downClientWriter.Close()
		downServerReader.Close()
		downServerWriter.Close()
	})

	// Build exclude paths
	excludePaths := []string{}
	excludePaths = append(excludePaths, syncClient.Options.ExcludePaths...)
	excludePaths = append(excludePaths, syncClient.Options.DownloadExcludePaths...)

	go func() {
		err := server.StartDownstreamServer(downServerReader, downClientWriter, &server.DownstreamOptions{
			RemotePath:   remote,
			ExcludePaths: excludePaths,
			ExitOnClose:  false,
		})
		if err != nil {
			panic(err)
		}
	}()

	// Start downstream client
	err := syncClient.InitDownstream(downClientReader, downServerWriter)
	if err != nil {
		t.Fatal(err)
	}

	// Start upstream server
	upClientReader, upClientWriter, _ := os.Pipe()
	upServerReader, upServerWriter, _ := os.Pipe()
	t.Cleanup(func() {
		upClientReader.Close()
		upClientWriter.Close()
		upServerReader.Close()
		upServerWriter.Close()
	})

	go func() {
		err := server.StartUpstreamServer(upServerReader, upClientWriter, &server.UpstreamOptions{
			UploadPath:  remote,
			ExludePaths: []string{},
			ExitOnClose: false,
		})
		if err != nil {
			panic(err)
		}
	}()

	// Start upstream client
	err = syncClient.InitUpstream(upClientReader, upServerWriter)
	if err != nil {
		t.Fatal(err)
	}
}

func TestInitialSync(t *testing.T) {
	for _, initialSync := range []latest.InitialSyncStrategy{latest.InitialSyncStrategyPreferLocal, latest.InitialSyncStrategyMirrorLocal} {
		t.Log("InitialSyncStrategy: " + initialSync)
		remote, local, outside := initTestDirs(t)

		filesToCheck, foldersToCheck := makeBasicTestCases()
		if initialSync == latest.InitialSyncStrategyMirrorLocal {
			filesToCheck = disableDownload(filesToCheck)
			foldersToCheck = disableDownload(foldersToCheck)
		}

		// Start the client
		syncClient, err := createTestSyncClient(local, append(filesToCheck, foldersToCheck...))
		if err != nil {
			t.Fatal(err)
		}
		defer syncClient.Stop(nil)
		syncClient.Options.InitialSync = initialSync

		// Set bandwidth limits
		syncClient.Options.DownstreamLimit = 1024
		syncClient.Options.UpstreamLimit = 512

		startTestSync(t, syncClient, remote)

		// Create test landscape
		err = createTestFilesAndFolders(local, remote, outside, filesToCheck, foldersToCheck)
		if err != nil {
			t.Fatal(err)
		}

		go syncClient.startUpstream()

		// Do initial sync
		err = syncClient.initialSync(nil, nil)
		if err != nil {
			t.Fatal(err)
		}

		checkFilesAndFolders(t, filesToCheck, foldersToCheck, local, remote, 15*time.Second)
	}
}

func TestNormalSync(t *testing.T) {
	remote, local, outside := initTestDirs(t)
	defer os.RemoveAll(remote)
	defer os.RemoveAll(local)
	defer os.RemoveAll(outside)

	filesToCheck, foldersToCheck := makeBasicTestCases()
	filesToCheck, foldersToCheck = makeRemoveAndRenameTestCases(filesToCheck, foldersToCheck)
	sort.Stable(foldersToCheck)

	syncClient, err := createTestSyncClient(local, append(filesToCheck, foldersToCheck...))
	if err != nil {
		t.Fatal(err)
	}
	defer syncClient.Stop(nil)

	// Start the downstream server
	downClientReader, downClientWriter, _ := os.Pipe()
	downServerReader, downServerWriter, _ := os.Pipe()
	defer downClientReader.Close()
	defer downClientWriter.Close()
	defer downServerReader.Close()
	defer downServerWriter.Close()

	// Build exclude paths
	excludePaths := []string{}
	excludePaths = append(excludePaths, syncClient.Options.ExcludePaths...)
	excludePaths = append(excludePaths, syncClient.Options.DownloadExcludePaths...)

	go func() {
		err := server.StartDownstreamServer(downServerReader, downClientWriter, &server.DownstreamOptions{
			RemotePath:   remote,
			ExcludePaths: excludePaths,
			ExitOnClose:  false,
		})
		if err != nil {
			panic(err)
		}
	}()

	// Start downstream client
	err = syncClient.InitDownstream(downClientReader, downServerWriter)
	if err != nil {
		t.Fatal(err)
	}

	// Start upstream server
	upClientReader, upClientWriter, _ := os.Pipe()
	upServerReader, upServerWriter, _ := os.Pipe()
	defer upClientReader.Close()
	defer upClientWriter.Close()
	defer upServerReader.Close()
	defer upServerWriter.Close()

	go func() {
		err := server.StartUpstreamServer(upServerReader, upClientWriter, &server.UpstreamOptions{
			UploadPath:  remote,
			ExludePaths: []string{},
			ExitOnClose: false,
		})
		if err != nil {
			panic(err)
		}
	}()
	// Start upstream client
	err = syncClient.InitUpstream(upClientReader, upServerWriter)
	if err != nil {
		t.Fatal(err)
	}

	syncClient.readyChan = make(chan bool)

	go syncClient.startUpstream()
	go syncClient.startDownstream()

	<-syncClient.readyChan

	t.Log("Sync is ready")

	err = createTestFilesAndFolders(local, remote, outside, filesToCheck, foldersToCheck)
	if err != nil {
		t.Error(err)
		return
	}
	checkFilesAndFolders(t, filesToCheck, foldersToCheck, local, remote, 15*time.Second)

	t.Log("Create test is done")

	filesToCheck, foldersToCheck, err = removeSomeTestFilesAndFolders(local, remote, filesToCheck, foldersToCheck, "_Remove")
	if err != nil {
		t.Error(err)
		return
	}
	checkFilesAndFolders(t, filesToCheck, foldersToCheck, local, remote, 15*time.Second)

	t.Log("Delete test is done")

	filesToCheck, foldersToCheck, err = renameSomeTestFilesAndFolders(local, remote, outside, filesToCheck, foldersToCheck)
	if err != nil {
		t.Error(err)
		return
	}
	checkFilesAndFolders(t, filesToCheck, foldersToCheck, local, remote, 15*time.Second)

	t.Log("Rename test is done")

	// @Florian TODO: Test upstream symlinks
}

func getSyncOptions(testCases testCaseList) Options {
	options := Options{
		ExcludePaths:         []string{},
		DownloadExcludePaths: []string{},
		UploadExcludePaths:   []string{},
		Verbose:              true,
		Log:                  log.GetInstance(),
	}

	for _, testCase := range testCases {
		/*
			All paths that should be in these ExcludePaths are marked like this with these strings.
			for Example: ignoreFileLocal
			The RenameTo... parts of some files contain those, too, but those use Big Letters so they are not excluded.
			For example: testFileLocal_RenameToIgnore
		*/
		if strings.Contains(testCase.path, "ignore") {
			options.ExcludePaths = append(options.ExcludePaths, testCase.path)
		} else if strings.Contains(testCase.path, "noDownload") {
			options.DownloadExcludePaths = append(options.DownloadExcludePaths, testCase.path)
		} else if strings.Contains(testCase.path, "noUpload") {
			options.UploadExcludePaths = append(options.UploadExcludePaths, testCase.path)
		} else if strings.HasSuffix(testCase.path, "_RenameToIgnore") {
			options.ExcludePaths = append(options.ExcludePaths, testCase.path+"After")
		} else if strings.HasSuffix(testCase.path, "_RenameToNoDownload") {
			options.DownloadExcludePaths = append(options.DownloadExcludePaths, testCase.path+"After")
		} else if strings.HasSuffix(testCase.path, "_RenameToNoUpload") {
			options.UploadExcludePaths = append(options.UploadExcludePaths, testCase.path+"After")
		}
	}

	return options
}

func makeBasicTestCases() (testCaseList, testCaseList) {
	filesToCheck := testCaseList{
		checkedFileOrFolder{
			path:                "testFileLocal",
			shouldExistInLocal:  true,
			shouldExistInRemote: true,
			editLocation:        editInLocal,
		},
		checkedFileOrFolder{
			path:                "ignoreFileLocal",
			shouldExistInLocal:  true,
			shouldExistInRemote: false,
			editLocation:        editInLocal,
		},
		checkedFileOrFolder{
			path:                "noDownloadFileLocal",
			shouldExistInLocal:  true,
			shouldExistInRemote: true,
			editLocation:        editInLocal,
		},
		checkedFileOrFolder{
			path:                "noUploadFileLocal",
			shouldExistInLocal:  true,
			shouldExistInRemote: false,
			editLocation:        editInLocal,
		},
	}

	foldersToCheck := testCaseList{
		checkedFileOrFolder{
			path:                "testFolder",
			shouldExistInLocal:  true,
			shouldExistInRemote: true,
			editLocation:        editInLocal,
		},
		checkedFileOrFolder{
			path:                "testFolderLocal",
			shouldExistInLocal:  true,
			shouldExistInRemote: true,
			editLocation:        editInLocal,
		},
		checkedFileOrFolder{
			path:                "ignoreFolderLocal",
			shouldExistInLocal:  true,
			shouldExistInRemote: false,
			editLocation:        editInLocal,
		},
		checkedFileOrFolder{
			path:                "noDownloadFolderLocal",
			shouldExistInLocal:  true,
			shouldExistInRemote: true,
			editLocation:        editInLocal,
		},
		checkedFileOrFolder{
			path:                "noUploadFolderLocal",
			shouldExistInLocal:  true,
			shouldExistInRemote: false,
			editLocation:        editInLocal,
		},
	}

	//Add Files and Folders that are edited in Remote
	filesToCheck = makeRemoteTestCases(filesToCheck)
	foldersToCheck = makeRemoteTestCases(foldersToCheck)

	filesToCheck = makeSymLinkTestCases(filesToCheck)
	foldersToCheck = makeSymLinkTestCases(foldersToCheck)

	//Add Files and Folders that are inside a shared testFolder
	filesToCheck = makeDeepTestCases(filesToCheck)
	foldersToCheck = makeDeepTestCases(foldersToCheck)

	return filesToCheck, foldersToCheck
}

func disableDownload(testCases testCaseList) testCaseList {
	for i, f := range testCases {
		if !strings.Contains(f.path, "Remote") || strings.Contains(f.path, "noUpload") {
			continue
		}
		testCases[i].shouldExistInLocal = false
		testCases[i].shouldExistInRemote = strings.Contains(f.path, "ignore") || strings.Contains(f.path, "noDownload")
	}
	return testCases
}

func makeRemoveAndRenameTestCases(filesToCheck testCaseList, foldersToCheck testCaseList) (testCaseList, testCaseList) {
	for n, array := range []testCaseList{filesToCheck, foldersToCheck} {
		for _, f := range array {
			if f.path == "testFolder" {
				continue
			}

			removeEquivalent := checkedFileOrFolder{
				path:                f.path + "_Remove",
				shouldExistInLocal:  f.shouldExistInLocal,
				shouldExistInRemote: f.shouldExistInRemote,
				editLocation:        f.editLocation,
				isSymLink:           f.isSymLink,
			}
			array = append(array, removeEquivalent)

			renameEquivalent := checkedFileOrFolder{
				path:                f.path + "_RenameToFullContext",
				shouldExistInLocal:  f.shouldExistInLocal,
				shouldExistInRemote: f.shouldExistInRemote,
				editLocation:        f.editLocation,
				isSymLink:           f.isSymLink,
			}
			array = append(array, renameEquivalent)

			isFullyIncluded, _ := regexp.Compile(`(testFolder\/)?(testFile|testFolder)(Local|Remote)$`)
			if isFullyIncluded.MatchString(f.path) {
				renameEquivalent = checkedFileOrFolder{
					path:                f.path + "_RenameToOutside",
					shouldExistInLocal:  f.shouldExistInLocal,
					shouldExistInRemote: f.shouldExistInRemote,
					editLocation:        f.editLocation,
					isSymLink:           f.isSymLink,
				}
				array = append(array, renameEquivalent)
				renameEquivalent = checkedFileOrFolder{
					path:                f.path + "_RenameToIgnore",
					shouldExistInLocal:  f.shouldExistInLocal,
					shouldExistInRemote: f.shouldExistInRemote,
					editLocation:        f.editLocation,
					isSymLink:           f.isSymLink,
				}
				array = append(array, renameEquivalent)
				renameEquivalent = checkedFileOrFolder{
					path:                f.path + "_RenameToNoDownload",
					shouldExistInLocal:  f.shouldExistInLocal,
					shouldExistInRemote: f.shouldExistInRemote,
					editLocation:        f.editLocation,
					isSymLink:           f.isSymLink,
				}
				array = append(array, renameEquivalent)
				renameEquivalent = checkedFileOrFolder{
					path:                f.path + "_RenameToNoUpload",
					shouldExistInLocal:  f.shouldExistInLocal,
					shouldExistInRemote: f.shouldExistInRemote,
					editLocation:        f.editLocation,
					isSymLink:           f.isSymLink,
				}
				array = append(array, renameEquivalent)
			}
		}

		if n == 0 {
			filesToCheck = array
		} else {
			foldersToCheck = array
		}
	}

	renameFilesFromOutside := testCaseList{
		checkedFileOrFolder{
			path:                "testFileOutsideToLocal_RenameToFullContext",
			shouldExistInLocal:  false,
			shouldExistInRemote: false,
			editLocation:        editOutside,
		},
		checkedFileOrFolder{
			path:                "testFileOutsideToRemote_RenameToFullContext",
			shouldExistInLocal:  false,
			shouldExistInRemote: false,
			editLocation:        editOutside,
		},
	}

	renameFolderFromOutside := testCaseList{
		checkedFileOrFolder{
			path:                "testFolderOutsideToLocal_RenameToFullContext",
			shouldExistInLocal:  false,
			shouldExistInRemote: false,
			editLocation:        editOutside,
		},
		checkedFileOrFolder{
			path:                "testFolderOutsideToRemote_RenameToFullContext",
			shouldExistInLocal:  false,
			shouldExistInRemote: false,
			editLocation:        editOutside,
		},
		checkedFileOrFolder{
			path:                "testFolder",
			shouldExistInLocal:  true,
			shouldExistInRemote: true,
			editLocation:        editOutside,
		},
	}

	renameFilesFromOutside = makeSymLinkTestCases(renameFilesFromOutside)
	renameFolderFromOutside = makeSymLinkTestCases(renameFolderFromOutside)

	renameFilesFromOutside = makeDeepTestCases(renameFilesFromOutside)
	renameFolderFromOutside = makeDeepTestCases(renameFolderFromOutside)

	filesToCheck = append(filesToCheck, renameFilesFromOutside...)
	foldersToCheck = append(foldersToCheck, renameFolderFromOutside...)

	return filesToCheck, foldersToCheck
}

func makeRemoteTestCases(testCases testCaseList) testCaseList {
	for _, f := range testCases {
		if strings.Contains(f.path, "Upload") {
			f.path = strings.ReplaceAll(f.path, "Upload", "Download")
		} else {
			f.path = strings.ReplaceAll(f.path, "Download", "Upload")
		}

		remoteEquivalent := checkedFileOrFolder{
			path:                strings.ReplaceAll(f.path, "Local", "Remote"),
			shouldExistInLocal:  f.shouldExistInRemote,
			shouldExistInRemote: f.shouldExistInLocal,
			editLocation:        editInRemote,
		}
		testCases = append(testCases, remoteEquivalent)
	}

	return testCases
}

func makeDeepTestCases(testCases testCaseList) testCaseList {
	for _, f := range testCases {
		if f.path == "testFolder" {
			continue
		}

		deepEquivalent := checkedFileOrFolder{
			path:                filepath.Join("testFolder", f.path),
			shouldExistInLocal:  f.shouldExistInLocal,
			shouldExistInRemote: f.shouldExistInRemote,
			editLocation:        f.editLocation,
		}
		testCases = append(testCases, deepEquivalent)
	}

	return testCases
}

func makeSymLinkTestCases(testCases testCaseList) testCaseList {
	for _, f := range testCases {
		if f.isSymLink || strings.Contains(f.path, "Remote") || f.path == "testFolder" {
			continue
		}

		deepEquivalent := checkedFileOrFolder{
			path:                strings.ReplaceAll(strings.ReplaceAll(f.path, "File", "SymLinkToFile"), "Folder", "SymLinkToFolder"),
			shouldExistInLocal:  f.shouldExistInLocal,
			shouldExistInRemote: f.shouldExistInRemote,
			editLocation:        f.editLocation,
			isSymLink:           true,
		}
		testCases = append(testCases, deepEquivalent)
	}

	return testCases
}

func createTestFilesAndFolders(local string, remote string, outside string, filesToCheck testCaseList, foldersToCheck testCaseList) error {
	for _, f := range foldersToCheck {
		createLocation := f.editLocation
		if f.isSymLink {
			createLocation = editSymLinkDir
		}

		parentDir, err := getParentDir(local, remote, outside, createLocation)
		if err != nil {
			return errors.Wrap(err, "get parent dir")
		}

		err = os.MkdirAll(path.Join(parentDir, f.path), 0755)
		if err != nil {
			return errors.Wrap(err, "make dir")
		}

		if f.isSymLink {
			symLinkParentDir, err := getParentDir(local, remote, outside, f.editLocation)
			if err != nil {
				return errors.Wrap(err, "get parent dir for symLink")
			}
			err = os.Symlink(path.Join(parentDir, f.path), path.Join(symLinkParentDir, f.path))
			if err != nil {
				return errors.Wrap(err, "make symLink")
			}
		}
	}

	for _, f := range filesToCheck {
		createLocation := f.editLocation
		if f.isSymLink {
			createLocation = editSymLinkDir
		}
		parentDir, err := getParentDir(local, remote, outside, createLocation)
		if err != nil {
			return errors.Wrap(err, "get parent dir from "+f.path)
		}

		err = os.WriteFile(path.Join(parentDir, f.path), []byte(fileContents), 0666)
		if err != nil {
			return errors.Wrap(err, "write file")
		}

		if f.isSymLink {
			symLinkParentDir, err := getParentDir(local, remote, outside, f.editLocation)
			if err != nil {
				return errors.Wrap(err, "get parent dir for symLink")
			}
			err = os.Symlink(path.Join(parentDir, f.path), path.Join(symLinkParentDir, f.path))
			if err != nil {
				return errors.Wrap(err, "make symLink")
			}
		}
	}

	return nil
}

func removeSomeTestFilesAndFolders(local string, remote string, filesToCheck testCaseList, foldersToCheck testCaseList, removeSuffix string) (testCaseList, testCaseList, error) {
	var completeSuffix string
	removeIfSuffixMatch := func(path string, f os.FileInfo, err error) error {
		if strings.HasSuffix(path, completeSuffix) {
			return os.RemoveAll(path)
		}
		return nil
	}

	completeSuffix = "Remote" + removeSuffix
	err := filepath.Walk(remote, removeIfSuffixMatch)
	if err != nil {
		return nil, nil, err
	}
	completeSuffix = "Local" + removeSuffix
	err = filepath.Walk(local, removeIfSuffixMatch)
	if err != nil {
		return nil, nil, err
	}

	for n, f := range filesToCheck {
		if strings.HasSuffix(f.path, removeSuffix) {
			filesToCheck[n].shouldExistInLocal = false
			filesToCheck[n].shouldExistInRemote = false
		}
	}

	for n, f := range foldersToCheck {
		if strings.HasSuffix(f.path, removeSuffix) {
			foldersToCheck[n].shouldExistInLocal = false
			foldersToCheck[n].shouldExistInRemote = false
		}
	}

	return filesToCheck, foldersToCheck, nil
}

func renameSomeTestFilesAndFolders(local string, remote string, outside string, filesToCheck testCaseList, foldersToCheck testCaseList) (testCaseList, testCaseList, error) {
	for n, array := range []testCaseList{filesToCheck, foldersToCheck} {
		for n, f := range array {
			if !strings.Contains(f.path, "_Rename") {
				continue
			}

			fromParentDir, err := getParentDir(local, remote, outside, f.editLocation)
			if err != nil {
				return nil, nil, errors.Wrap(err, "get parent dir")
			}
			fromPath := path.Join(fromParentDir, f.path)

			var toParentDir string
			if strings.HasSuffix(f.path, "_RenameToOutside") {
				toParentDir = outside
			} else if strings.Contains(f.path, "Local_Rename") {
				toParentDir = local
			} else if strings.Contains(f.path, "Remote_Rename") {
				toParentDir = remote
			}

			f.path = f.path + "After"
			toPath := path.Join(toParentDir, f.path)

			err = os.Rename(fromPath, toPath)
			if err != nil {
				return nil, nil, errors.Wrap(err, "rename")
			}

			if strings.HasSuffix(f.path, "_RenameToFullContextAfter") {
				f.shouldExistInLocal = true
				f.shouldExistInRemote = true
			} else if strings.HasSuffix(f.path, "_RenameToNoDownloadAfter") {
				f.shouldExistInRemote = true
				f.shouldExistInLocal = f.editLocation == editInLocal
			} else if strings.HasSuffix(f.path, "_RenameToNoUploadAfter") {
				f.shouldExistInLocal = true
				f.shouldExistInRemote = f.editLocation == editInRemote
			} else if strings.HasSuffix(f.path, "_RenameToIgnoreAfter") {
				f.shouldExistInLocal = f.editLocation == editInLocal
				f.shouldExistInRemote = f.editLocation == editInRemote
			} else if strings.HasSuffix(f.path, "_RenameToOutsideAfter") {
				f.shouldExistInLocal = false
				f.shouldExistInRemote = false
			} else {
				return nil, nil, errors.New("Bad rename suffix of " + f.path)
			}

			array[n] = f
		}

		if n == 0 {
			filesToCheck = array
		} else {
			foldersToCheck = array
		}
	}

	return filesToCheck, foldersToCheck, nil
}

func TestCreateDirInFileMap(t *testing.T) {
	sync := Sync{
		fileIndex: newFileIndex(),
	}

	sync.fileIndex.CreateDirInFileMap("/TestDir1/TestDir2/TestDir3/TestDir4")

	if len(sync.fileIndex.fileMap) != 4 {
		t.Fatal("Create dir in file map failed!")
	}
}

func TestRemoveDirInFileMap(t *testing.T) {
	sync := Sync{
		fileIndex: newFileIndex(),
	}

	sync.fileIndex.fileMap = map[string]*FileInformation{
		"/TestDir": {
			Name:        "/TestDir",
			IsDirectory: true,
		},
		"/TestDir/File1": {
			Name:        "/TestDir/File1",
			Size:        1234,
			Mtime:       1234,
			IsDirectory: false,
		},
		"/TestDir2": {
			Name:        "/TestDir2",
			IsDirectory: true,
		},
	}

	sync.fileIndex.RemoveDirInFileMap("/TestDir")

	if len(sync.fileIndex.fileMap) != 1 {
		t.Fatal("Remove dir in file map failed!")
	}
}

// TestInitialSyncConflict tests the documented conflict resolution of every initial sync
// strategy when a file exists on both sides with different content, for both mtime orderings.
// Documented semantics (docs/pages/configuration/dev/connections/file-sync.mdx):
//   - mirrorLocal / preferLocal: prefer the local file
//   - mirrorRemote / preferRemote: prefer the container file, regardless of mtimes
//   - preferNewest: prefer the newer file
//   - keepAll: keep both, local file stays untouched
func TestInitialSyncConflict(t *testing.T) {
	localNewerTime := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	remoteNewerTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	const localContent = "local"
	const remoteContent = "remote"

	strategies := []latest.InitialSyncStrategy{
		latest.InitialSyncStrategyMirrorLocal,
		latest.InitialSyncStrategyPreferLocal,
		latest.InitialSyncStrategyMirrorRemote,
		latest.InitialSyncStrategyPreferRemote,
		latest.InitialSyncStrategyPreferNewest,
		latest.InitialSyncStrategyKeepAll,
	}

	for _, strategy := range strategies {
		for _, tc := range []struct {
			name        string
			localMtime  time.Time
			remoteMtime time.Time
		}{
			{"local_newer", localNewerTime, remoteNewerTime},
			{"remote_newer", remoteNewerTime, localNewerTime},
		} {
			t.Run(string(strategy)+"/"+tc.name, func(t *testing.T) {
				remote, local, _ := initTestDirs(t)

				localConflict := filepath.Join(local, "conflict.txt")
				remoteConflict := filepath.Join(remote, "conflict.txt")
				localOnly := filepath.Join(local, "localOnly.txt")
				remoteOnly := filepath.Join(remote, "remoteOnly.txt")

				writeTestFileWithMtime(t, localConflict, localContent, tc.localMtime)
				writeTestFileWithMtime(t, remoteConflict, remoteContent, tc.remoteMtime)
				writeTestFileWithMtime(t, localOnly, localContent, tc.localMtime)
				writeTestFileWithMtime(t, remoteOnly, remoteContent, tc.remoteMtime)

				syncClient, err := createTestSyncClient(local, testCaseList{})
				if err != nil {
					t.Fatal(err)
				}
				defer syncClient.Stop(nil)
				syncClient.Options.InitialSync = strategy

				startTestSync(t, syncClient, remote)
				go syncClient.startUpstream()

				err = syncClient.initialSync(nil, nil)
				if err != nil {
					t.Fatal(err)
				}

				// Which side wins the conflict locally and remotely
				preferLocal := strategy == latest.InitialSyncStrategyMirrorLocal ||
					strategy == latest.InitialSyncStrategyPreferLocal
				preferRemote := strategy == latest.InitialSyncStrategyMirrorRemote ||
					strategy == latest.InitialSyncStrategyPreferRemote
				mirrorLocal := strategy == latest.InitialSyncStrategyMirrorLocal
				mirrorRemote := strategy == latest.InitialSyncStrategyMirrorRemote
				localIsNewer := tc.localMtime.After(tc.remoteMtime)

				var expectedLocalContent, expectedRemoteContent string
				switch {
				case preferLocal:
					expectedLocalContent, expectedRemoteContent = localContent, localContent
				case preferRemote:
					expectedLocalContent, expectedRemoteContent = remoteContent, remoteContent
				case strategy == latest.InitialSyncStrategyPreferNewest:
					if localIsNewer {
						expectedLocalContent, expectedRemoteContent = localContent, localContent
					} else {
						expectedLocalContent, expectedRemoteContent = remoteContent, remoteContent
					}
				default: // keepAll
					expectedLocalContent, expectedRemoteContent = localContent, remoteContent
				}

				assertTestFileContent(t, localConflict, expectedLocalContent)

				// local-only files are deleted only by mirrorRemote
				assertTestFileExistence(t, localOnly, !mirrorRemote)

				// Uploads are applied asynchronously by the upstream, so poll for the remote state
				checkTestFileContentEventually(t, remoteConflict, expectedRemoteContent, 10*time.Second)

				// remote-only files are deleted only by mirrorLocal
				checkTestFileExistenceEventually(t, filepath.Join(local, "remoteOnly.txt"), !mirrorLocal, 10*time.Second)
				checkTestFileExistenceEventually(t, remoteOnly, !mirrorLocal, 10*time.Second)
				checkTestFileExistenceEventually(t, filepath.Join(remote, "localOnly.txt"), !mirrorRemote, 10*time.Second)
			})
		}
	}
}

func writeTestFileWithMtime(t *testing.T, path string, content string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func assertTestFileContent(t *testing.T, path string, expected string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != expected {
		t.Fatalf("unexpected content of %s: expected %q, got %q", path, expected, string(content))
	}
}

func assertTestFileExistence(t *testing.T, path string, shouldExist bool) {
	t.Helper()
	_, err := os.Stat(path)
	if shouldExist && err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	} else if !shouldExist && err == nil {
		t.Fatalf("expected %s to not exist", path)
	}
}

func checkTestFileContentEventually(t *testing.T, path string, expected string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		content, err := os.ReadFile(path)
		if err == nil && string(content) == expected {
			return
		}
		if time.Now().After(deadline) {
			if err != nil {
				t.Fatalf("expected %s to contain %q, but reading it failed: %v", path, expected, err)
			}
			t.Fatalf("unexpected content of %s: expected %q, got %q", path, expected, string(content))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func checkTestFileExistenceEventually(t *testing.T, path string, shouldExist bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		_, err := os.Stat(path)
		if (err == nil) == shouldExist {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected existence of %s to be %v", path, shouldExist)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
