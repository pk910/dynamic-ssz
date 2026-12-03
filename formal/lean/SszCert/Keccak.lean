/-!
# Keccak-256

The Ethereum variant of Keccak (pre-FIPS padding `0x01`), as a second
compression function for the oracle: the model is stated for an arbitrary
`Merkle.HashAlg`, and this gives it a real one besides SHA-256. Executable only;
nothing is proved about it, and nothing depends on its properties.
-/

namespace Keccak

/-- Round constants of Keccak-f[1600]. -/
def roundConstants : Array UInt64 := #[
  0x0000000000000001, 0x0000000000008082, 0x800000000000808A, 0x8000000080008000,
  0x000000000000808B, 0x0000000080000001, 0x8000000080008081, 0x8000000000008009,
  0x000000000000008A, 0x0000000000000088, 0x0000000080008009, 0x000000008000000A,
  0x000000008000808B, 0x800000000000008B, 0x8000000000008089, 0x8000000000008003,
  0x8000000000008002, 0x8000000000000080, 0x000000000000800A, 0x800000008000000A,
  0x8000000080008081, 0x8000000000008080, 0x0000000080000001, 0x8000000080008008]

/-- Rotation offsets, indexed by lane `x + 5*y`. -/
def rotations : Array Nat := #[
   0,  1, 62, 28, 27,
  36, 44,  6, 55, 20,
   3, 10, 43, 25, 39,
  41, 45, 15, 21,  8,
  18,  2, 61, 56, 14]

def rotl (w : UInt64) (n : Nat) : UInt64 :=
  if n % 64 == 0 then w else (w <<< (UInt64.ofNat (n % 64))) ||| (w >>> (UInt64.ofNat (64 - n % 64)))

def lane (s : Array UInt64) (x y : Nat) : UInt64 := s[x + 5 * y]!

/-- One round of Keccak-f[1600]. -/
def round (s : Array UInt64) (rc : UInt64) : Array UInt64 := Id.run do
  -- θ
  let mut c : Array UInt64 := Array.replicate 5 0
  for x in [0:5] do
    c := c.set! x (lane s x 0 ^^^ lane s x 1 ^^^ lane s x 2 ^^^ lane s x 3 ^^^ lane s x 4)
  let mut a := s
  for x in [0:5] do
    let d := c[(x + 4) % 5]! ^^^ rotl c[(x + 1) % 5]! 1
    for y in [0:5] do
      a := a.set! (x + 5 * y) (a[x + 5 * y]! ^^^ d)
  -- ρ and π
  let mut b : Array UInt64 := Array.replicate 25 0
  for x in [0:5] do
    for y in [0:5] do
      let nx := y
      let ny := (2 * x + 3 * y) % 5
      b := b.set! (nx + 5 * ny) (rotl (lane a x y) rotations[x + 5 * y]!)
  -- χ
  let mut r : Array UInt64 := Array.replicate 25 0
  for x in [0:5] do
    for y in [0:5] do
      r := r.set! (x + 5 * y) (lane b x y ^^^ ((~~~ lane b ((x + 1) % 5) y) &&& lane b ((x + 2) % 5) y))
  -- ι
  return r.set! 0 (r[0]! ^^^ rc)

def keccakF (s : Array UInt64) : Array UInt64 :=
  roundConstants.foldl round s

def bytesToLane (bs : List UInt8) : UInt64 :=
  bs.reverse.foldl (fun acc b => (acc <<< 8) ||| b.toUInt64) 0

def laneToBytes (w : UInt64) : List UInt8 :=
  (List.range 8).map fun i => ((w >>> (UInt64.ofNat (8 * i))) &&& 0xff).toUInt8

/-- Absorb one 136-byte block into the state. -/
def absorb (s : Array UInt64) (block : List UInt8) : Array UInt64 := Id.run do
  let mut a := s
  for i in [0:17] do
    a := a.set! i (a[i]! ^^^ bytesToLane ((block.drop (8 * i)).take 8))
  return keccakF a

/-- Keccak-256 of a message: rate 136 bytes, padding `0x01 … 0x80`. -/
def keccak256 (msg : List UInt8) : List UInt8 := Id.run do
  let rate := 136
  let padLen := rate - msg.length % rate
  let padding : List UInt8 :=
    if padLen == 1 then [0x81]
    else [0x01] ++ List.replicate (padLen - 2) 0 ++ [0x80]
  let padded := msg ++ padding
  let mut s : Array UInt64 := Array.replicate 25 0
  let mut rest := padded
  while rest.length ≥ rate do
    s := absorb s (rest.take rate)
    rest := rest.drop rate
  return ((List.range 4).map fun i => laneToBytes s[i]!).flatten

end Keccak
