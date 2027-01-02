#import <Foundation/Foundation.h>
#import <CoreBluetooth/CoreBluetooth.h>
#import "_cgo_export.h"

// One serial queue per operation. Detach delegates and invalidate the handle
// on that same queue before Go releases it, including on partial setup.
@interface ACSRadio : NSObject<CBCentralManagerDelegate,CBPeripheralDelegate>
@property(nonatomic) uintptr_t token;
@property(nonatomic,strong) dispatch_queue_t queue;
@property(nonatomic,strong) CBCentralManager *manager;
@property(nonatomic,strong) NSUUID *target;
@property(nonatomic,strong) CBPeripheral *peer;
@property(nonatomic,strong) CBCharacteristic *tx, *rx, *events;
@property(nonatomic) BOOL failed;
@end

static CBUUID *acsUUID(int n) {
    return [CBUUID UUIDWithString:[NSString stringWithFormat:@"0000397%d-817c-48df-8db2-476a8134ede0",n]];
}

@implementation ACSRadio
- (void)fail:(int)kind reason:(NSString *)reason {
    if (_failed) return;
    _failed = YES;
    if (_token) acsEvent(_token,kind,NULL,(char *)reason.UTF8String,NULL,0);
}
- (void)centralManagerDidUpdateState:(CBCentralManager *)cm {
    if (!_token) return;
    switch (cm.state) {
    case CBManagerStateUnknown: return;
    case CBManagerStateUnauthorized: [self fail:4 reason:@"access denied"]; return;
    case CBManagerStatePoweredOff: [self fail:6 reason:@"powered off"]; return;
    case CBManagerStateUnsupported: [self fail:7 reason:@"BLE unsupported"]; return;
    case CBManagerStatePoweredOn: break;
    default: [self fail:6 reason:@"resetting"]; return;
    }
    if (!_target) {
        [cm scanForPeripheralsWithServices:nil options:nil];
    } else if (!_peer) {
        _peer = [cm retrievePeripheralsWithIdentifiers:@[_target]].firstObject;
        if (!_peer) { [self fail:5 reason:@"unknown peripheral"]; return; }
        _peer.delegate = self;
        [cm connectPeripheral:_peer options:nil];
    }
}
- (void)centralManager:(CBCentralManager *)cm didDiscoverPeripheral:(CBPeripheral *)peer
     advertisementData:(NSDictionary *)adv RSSI:(NSNumber *)rssi {
    if (!_token || _target) return;
    NSString *name = adv[CBAdvertisementDataLocalNameKey];
    if (!name.length) name = peer.name;
    if (name.length) acsEvent(_token,0,(char *)peer.identifier.UUIDString.lowercaseString.UTF8String,
                               (char *)name.UTF8String,NULL,rssi.intValue);
}
- (void)centralManager:(CBCentralManager *)cm didConnectPeripheral:(CBPeripheral *)p {
    if (_token && p == _peer) [p discoverServices:@[acsUUID(0)]];
}
- (void)centralManager:(CBCentralManager *)cm didFailToConnectPeripheral:(CBPeripheral *)p error:(NSError *)err {
    [self fail:5 reason:err.localizedDescription ?: @"connection failed"];
}
- (void)centralManager:(CBCentralManager *)cm didDisconnectPeripheral:(CBPeripheral *)p error:(NSError *)err {
    [self fail:5 reason:@"disconnected"];
}
- (void)peripheral:(CBPeripheral *)p didModifyServices:(NSArray<CBService *> *)invalidated {
    if (!_token || p != _peer) return;
    for (CBService *s in invalidated) {
        if ([s.UUID isEqual:acsUUID(0)]) {
            _tx = _rx = _events = nil;
            [self fail:5 reason:@"ACS service invalidated"];
            return;
        }
    }
}
- (void)peripheral:(CBPeripheral *)p didDiscoverServices:(NSError *)err {
    if (!_token) return;
    if (!err) for (CBService *s in p.services) {
        if ([s.UUID isEqual:acsUUID(0)]) {
            [p discoverCharacteristics:@[acsUUID(1),acsUUID(2),acsUUID(3)] forService:s];
            return;
        }
    }
    [self fail:5 reason:@"ACS service unavailable"];
}
- (void)peripheral:(CBPeripheral *)p didDiscoverCharacteristicsForService:(CBService *)s error:(NSError *)err {
    if (!_token) return;
    for (CBCharacteristic *ch in s.characteristics) {
        if ([ch.UUID isEqual:acsUUID(1)]) _tx = ch;
        if ([ch.UUID isEqual:acsUUID(2)]) _rx = ch;
        if ([ch.UUID isEqual:acsUUID(3)]) _events = ch;
    }
    if (err || !_tx || !_rx || !_events) {
        [self fail:5 reason:@"ACS characteristics unavailable"]; return;
    }
    if (!(_tx.properties & CBCharacteristicPropertyWriteWithoutResponse)) {
        [self fail:7 reason:@"write without response unavailable"]; return;
    }
    [p setNotifyValue:YES forCharacteristic:_rx];
    [p setNotifyValue:YES forCharacteristic:_events];
}
- (void)peripheral:(CBPeripheral *)p didUpdateNotificationStateForCharacteristic:(CBCharacteristic *)ch error:(NSError *)err {
    if (!_token) return;
    if (err || !ch.isNotifying) { [self fail:5 reason:@"notification setup failed"]; return; }
    if (_rx.isNotifying && _events.isNotifying) {
        acsEvent(_token,1,NULL,NULL,NULL,(int)[p maximumWriteValueLengthForType:CBCharacteristicWriteWithoutResponse]);
    }
}
- (void)peripheral:(CBPeripheral *)p didUpdateValueForCharacteristic:(CBCharacteristic *)ch error:(NSError *)err {
    if (!_token) return;
    if (err) { [self fail:5 reason:@"notification failed"]; return; }
    if (ch == _rx || ch == _events) {
        NSData *value = ch.value;
        acsEvent(_token,ch == _rx ? 2 : 3,NULL,NULL,(void *)value.bytes,(int)value.length);
    }
}
@end

void *acsStart(uintptr_t token, const char *identifier) {
    @autoreleasepool {
        ACSRadio *r = [ACSRadio new];
        r.token = token;
        if (*identifier) {
            r.target = [[NSUUID alloc] initWithUUIDString:[NSString stringWithUTF8String:identifier]];
            if (!r.target) return NULL;
        }
        r.queue = dispatch_queue_create("org.acs-go-sdk.central",DISPATCH_QUEUE_SERIAL);
        r.manager = [[CBCentralManager alloc] initWithDelegate:r queue:r.queue
            options:@{CBCentralManagerOptionShowPowerAlertKey:@NO}];
        return (__bridge_retained void *)r;
    }
}
void acsStop(void *ptr) {
    @autoreleasepool {
        ACSRadio *r = (__bridge_transfer ACSRadio *)ptr;
        dispatch_sync(r.queue, ^{
            r.token = 0;
            r.manager.delegate = nil;
            r.peer.delegate = nil;
            if (r.manager.isScanning) [r.manager stopScan];
            if (r.rx.isNotifying) [r.peer setNotifyValue:NO forCharacteristic:r.rx];
            if (r.events.isNotifying) [r.peer setNotifyValue:NO forCharacteristic:r.events];
            if (r.peer) [r.manager cancelPeripheralConnection:r.peer];
        });
    }
}
int acsWrite(void *ptr, const void *bytes, int count) {
    @autoreleasepool {
        ACSRadio *r = (__bridge ACSRadio *)ptr;
        __block int result = 0;
        dispatch_sync(r.queue, ^{
            if (r.failed || !r.tx || r.peer.state != CBPeripheralStateConnected) result = -1;
            else if (r.peer.canSendWriteWithoutResponse) {
                [r.peer writeValue:[NSData dataWithBytes:bytes length:count]
                    forCharacteristic:r.tx type:CBCharacteristicWriteWithoutResponse];
                result = 1;
            }
        });
        return result;
    }
}
