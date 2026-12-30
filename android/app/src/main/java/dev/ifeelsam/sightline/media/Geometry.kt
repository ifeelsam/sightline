package dev.ifeelsam.sightline.media

/** How the phone is held and what that means for the picture. Angles are clockwise degrees. */
object Geometry {
    /** Turn needed to make the picture upright, on top of the sensor's own mounting. */
    fun turn(front: Boolean, device: Int) = if (front) (360 - device) % 360 else device % 360

    /** Whether the upright picture is wider than tall. */
    fun isLandscape(sensorOrientation: Int, turn: Int) = (sensorOrientation + turn) % 180 == 0

    /**
     * Maps a point in the upright picture (0..1 from the top left) to the
     * sensor's own picture, undoing a clockwise turn of [total] degrees.
     */
    fun toSensor(x: Float, y: Float, total: Int): Pair<Float, Float> = when (total % 360) {
        90 -> y to 1 - x
        180 -> 1 - x to 1 - y
        270 -> 1 - y to x
        else -> x to y
    }

    /** Rounds a sensor angle to 0/90/180/270, staying at [current] near the diagonals. */
    fun snap(angle: Int, current: Int): Int {
        val off = Math.floorMod(angle - current + 180, 360) - 180
        return if (kotlin.math.abs(off) <= 60) current else (angle + 45) / 90 % 4 * 90
    }
}
