// Package nfs serves Capybara host files over NFSv4.2 and ONC RPC/TCP.
// The kernel supplies opaque, export-relative file numbers. No client
// string is ever interpreted as an absolute path.
package nfs

import (
	"errors"
	"io/fs"
	"syscall"
)

// NFSv4.2 wire values (RFC 7863).
const (
	opAccess          = 3
	opClose           = 4
	opCommit          = 5
	opCreate          = 6
	opGetAttr         = 9
	opGetFH           = 10
	opLock            = 12
	opLockT           = 13
	opLockU           = 14
	opLookup          = 15
	opLookupP         = 16
	opNVerify         = 17
	opOpen            = 18
	opOpenDowngrade   = 21
	opPutFH           = 22
	opPutPubFH        = 23
	opPutRootFH       = 24
	opRead            = 25
	opReadDir         = 26
	opReadLink        = 27
	opRemove          = 28
	opRename          = 29
	opRestoreFH       = 31
	opSaveFH          = 32
	opSecInfo         = 33
	opSetAttr         = 34
	opVerify          = 37
	opWrite           = 38
	opBindConn        = 41
	opExchangeID      = 42
	opCreateSession   = 43
	opDestroySession  = 44
	opFreeStateID     = 45
	opSecInfoNoName   = 52
	opSequence        = 53
	opTestStateID     = 55
	opDestroyClientID = 57
	opReclaimComplete = 58
	opIOAdvise        = 63
	opReadPlus        = 68
	opSeek            = 69
	opClone           = 71
	opIllegal         = 10044
)

const (
	ok                 = 0
	noEnt              = 2
	ioError            = 5
	nxio               = 6
	access             = 13
	exists             = 17
	crossDevice        = 18
	notDir             = 20
	isDir              = 21
	invalid            = 22
	tooLarge           = 27
	noSpace            = 28
	readOnly           = 30
	nameTooLong        = 63
	notEmpty           = 66
	stale              = 70
	badHandle          = 10001
	badCookie          = 10003
	notSupported       = 10004
	tooSmall           = 10005
	badType            = 10007
	delay              = 10008
	same               = 10009
	denied             = 10010
	locked             = 10012
	shareDenied        = 10015
	resource           = 10018
	noFileHandle       = 10020
	minorMismatch      = 10021
	staleClient        = 10022
	staleState         = 10023
	oldState           = 10024
	badState           = 10025
	notSame            = 10027
	restoreFH          = 10030
	attrNotSupported   = 10032
	noGrace            = 10033
	badXDR             = 10036
	locksHeld          = 10037
	openMode           = 10038
	badOwner           = 10039
	badName            = 10041
	badRange           = 10042
	illegal            = 10044
	badSession         = 10052
	badSlot            = 10053
	completeAlready    = 10054
	sequenceMisordered = 10063
	sequencePosition   = 10064
	requestTooBig      = 10065
	replyTooBig        = 10066
	cacheTooSmall      = 10067
	tooManyOps         = 10070
	notInSession       = 10071
	clientBusy         = 10074
	falseRetry         = 10076
	badHighSlot        = 10077
	notOnlyOp          = 10081
)

func status(err error) uint32 {
	switch {
	case err == nil:
		return ok
	case errors.Is(err, fs.ErrNotExist):
		return noEnt
	case errors.Is(err, fs.ErrExist):
		return exists
	case errors.Is(err, fs.ErrPermission):
		return access
	case errors.Is(err, fs.ErrInvalid):
		return invalid
	}
	switch err {
	case syscall.EXDEV:
		return crossDevice
	case syscall.ESTALE:
		return stale
	case syscall.EROFS:
		return readOnly
	case syscall.ENOSPC:
		return noSpace
	case syscall.ENOTDIR:
		return notDir
	case syscall.EISDIR:
		return isDir
	case syscall.ENOTEMPTY:
		return notEmpty
	case syscall.ENAMETOOLONG:
		return nameTooLong
	case syscall.EFBIG:
		return tooLarge
	case syscall.EAGAIN, syscall.EBUSY:
		return delay
	case syscall.ENOTSUP, syscall.ENOSYS:
		return notSupported
	case syscall.EMFILE, syscall.ENOMEM:
		return resource
	}
	return ioError
}
